package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pluginName        = "model-transparency"
	pluginDisplayName = "Model Transparency"
	pluginAuthor      = "local"
	pluginRepo        = "local/unpublished"
	routeP            = "/model-transparency"
)

var plugVer = "0.1.0"

type pluginState struct {
	mu         sync.Mutex
	cfg        Config
	baseCfg    Config
	configYAML []byte
	pluginDir  string
	// cfgUpdateMu serializes configuration mutations; sidecar I/O runs under
	// this lock only, never under mu, so dispatch is never blocked by it.
	cfgUpdateMu sync.Mutex
	// interceptOn mirrors cfg.InterceptResponses for lock-free dispatch/capability.
	interceptOn atomic.Bool
	last        *RunReport
	// sensNow: credential forms
	sensNow *sensSet
	sensRun *sensSet
	// sensTrust: invocation passed
	sensTrust bool
	// sensVerified: a trusted CPA
	sensVerified bool
	startedAt    time.Time
	stop         chan struct{}
}

var startD = 3 * time.Second
var newBgTicker = func(d time.Duration) (<-chan time.Time, func()) {
	ticker := time.NewTicker(d)
	return ticker.C, ticker.Stop
}
var activeBg = struct {
	sync.Mutex
	stop chan struct{}
	done sync.WaitGroup
}{}

func stopBgLocked() {
	if activeBg.stop != nil {
		close(activeBg.stop)
		activeBg.stop = nil
	}
	activeBg.done.Wait()
}
func stopBg() { activeBg.Lock(); defer activeBg.Unlock(); stopBgLocked() }
func buildPlug(configYAML []byte, pluginDir string) (*pluginState, error) {
	cfg, errParse := parseConfig(configYAML)
	if errParse != nil {
		return nil, errParse
	}
	p := &pluginState{
		baseCfg:    cfg,
		cfg:        loadPluginOverrides(cfg, pluginDir),
		configYAML: append([]byte(nil), configYAML...),
		pluginDir:  pluginDir,
		startedAt:  time.Now().UTC(),
		stop:       make(chan struct{}),
	}
	p.interceptOn.Store(p.cfg.InterceptResponses)
	return p, nil
}
func (p *pluginState) metadata() pluginapi.Metadata {
	return pluginapi.Metadata{
		Name:             pluginDisplayName,
		Version:          plugVer,
		Author:           pluginAuthor,
		GitHubRepository: pluginRepo,
		ConfigFields: []pluginapi.ConfigField{
			{Name: "config_path", Type: pluginapi.ConfigFieldTypeString,
				Description: "CPA config.yaml path; omitted = host -config or ./config.yaml."},
			{Name: "providers", Type: pluginapi.ConfigFieldTypeArray, Default: []string{},
				Description: "Provider filter; empty = all enabled."},
			{Name: "include_disabled", Type: pluginapi.ConfigFieldTypeBoolean, Default: false,
				Description: "Also sync disabled providers."},
			{Name: "mode", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: []string{"missing", "always"}, Default: "missing",
				Description: "missing: fill empties, overwrite only overwrite_fields; always: recompute fields."},
			{Name: "fields", Type: pluginapi.ConfigFieldTypeArray, Default: allF,
				Description: "Fields to sync (see defaults)."},
			{Name: "overwrite_fields", Type: pluginapi.ConfigFieldTypeArray, Default: []string{},
				Description: "Missing-mode fields to overwrite; empty = never."},
			{Name: "timeout_seconds", Type: pluginapi.ConfigFieldTypeInteger, Default: defaultTimeoutSec,
				Description: "Upstream timeout (seconds)."},
			{Name: "backup_keep", Type: pluginapi.ConfigFieldTypeInteger, Default: defaultBackupKeep,
				Description: "Backups retained; deploy-* never pruned."},
			{Name: "sync_on_start", Type: pluginapi.ConfigFieldTypeBoolean, Default: true,
				Description: "Sync once at load."},
			{Name: "intercept_responses", Type: pluginapi.ConfigFieldTypeBoolean, Default: false,
				Description: "Opt-in response interceptor (reasoning_efforts injection); omitted/false keeps sync-only (no interceptor capability or dispatch), true enables interception."},
			{Name: "dry_run_on_start", Type: pluginapi.ConfigFieldTypeBoolean, Default: false,
				Description: "Startup sync = preview only."},
			{Name: "interval_minutes", Type: pluginapi.ConfigFieldTypeInteger, Default: 0,
				Description: "Sync every N minutes (0 = off)."},
			{Name: "models_paths", Type: pluginapi.ConfigFieldTypeObject, Default: map[string]string{},
				Description: "Per-provider models path; omitted = auto."},
			{Name: "api_keys", Type: pluginapi.ConfigFieldTypeObject, Default: map[string]string{},
				Description: "Per-provider key; omitted = first configured."},
			{Name: "api_key", Type: pluginapi.ConfigFieldTypeString,
				Description: "Deprecated single key; needs one provider. Prefer api_keys."},
			{Name: "upstream_models_path", Type: pluginapi.ConfigFieldTypeString, Default: defUpDir,
				Description: "Deprecated global path. Prefer models_paths."},
		},
	}
}
func (p *pluginState) RegisterManagement(_ context.Context, _ pluginapi.ManagementRegistrationRequest) (pluginapi.ManagementRegistrationResponse, error) {
	makeRoute := func(method, path, description string) pluginapi.ManagementRoute {
		return pluginapi.ManagementRoute{
			Method:      method,
			Path:        path,
			Description: description,
			Handler:     p,
		}
	}
	return pluginapi.ManagementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			makeRoute("GET", routeP+"/status", "Last model metadata sync report"),
			makeRoute("GET", routeP+"/config", "Effective plugin configuration (with editable values)"),
			makeRoute("POST", routeP+"/config", "Update editable plugin configuration (persisted as plugin-side overrides)"),
			makeRoute("GET", routeP+"/preview", "Preview patch without writing"),
			makeRoute("POST", routeP+"/sync", "Sync missing metadata from upstream"),
			makeRoute("GET", routeP+changePath, "Model metadata sync change history"),
		},
		Resources: []pluginapi.ResourceRoute{
			{Path: changePath, Menu: pluginDisplayName, Description: "Status, effective configuration, and model metadata sync history for the Model Transparency plugin.", Handler: p},
			{Path: changelogScriptPath, Handler: p},
		},
	}, nil
}
func (p *pluginState) HandleManagement(ctx context.Context, req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	path := req.Path
	if idx := len("/v0/management"); len(path) > idx && path[:idx] == "/v0/management" {
		path = path[idx:]
	}
	switch {
	case req.Method == "GET" && path == routeP+"/status":
		return jsonResp(200, p.statusP())
	case req.Method == "GET" && path == routeP+"/config":
		return jsonResp(200, p.cfgPayEdit())
	case req.Method == "POST" && path == routeP+"/config":
		return p.updateConfigP(req)
	case (req.Method == "GET" || req.Method == "POST") && path == routeP+"/preview":
		return p.handleSync(ctx, req, true)
	case req.Method == "POST" && path == routeP+"/sync":
		return p.handleSync(ctx, req, false)
	case req.Method == "GET" && path == routeP+changePath:
		return p.historyResponse(req)
	case req.Method == "GET" && path == changelogResBase+changePath:
		return changelogRes("text/html; charset=utf-8", changelogPage), nil
	case req.Method == "GET" && path == changelogResBase+changelogScriptPath:
		return changelogRes("text/javascript; charset=utf-8", changelogScript), nil
	default:
		return jsonResp(404, map[string]any{"ok": false, "error": "not found", "path": path, "method": req.Method})
	}
}
func (p *pluginState) handleSync(ctx context.Context, req pluginapi.ManagementRequest, forceDryRun bool) (pluginapi.ManagementResponse, error) {
	dryRun := forceDryRun
	if !forceDryRun && req.Query != nil {
		switch req.Query.Get("dry_run") {
		case "1", "true", "yes":
			dryRun = true
		}
	}
	provider := ""
	if req.Query != nil {
		provider = req.Query.Get("provider")
	}
	report, errRun := p.runSync(ctx, syncOpts{DryRun: dryRun, Provider: provider})
	if errRun != nil {
		status := 502
		if errors.Is(errRun, errNoProviderMatched) || (report != nil && report.ConfigHashBefore == "") {
			status = 400
		}
		return jsonResp(status, report)
	}
	return jsonResp(200, report)
}
func (p *pluginState) statusP() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]any{
		"ok":         true,
		"plugin":     pluginName,
		"version":    plugVer,
		"started_at": p.startedAt.Format(time.RFC3339),
		"config":     p.viewCfgLocked(),
	}
	if p.last != nil {
		out["last_run"] = p.last
	}
	return out
}
func (p *pluginState) cfgPay() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{"ok": true, "config": p.viewCfgLocked(), "raw_config_yaml": p.redactYAML()}
}
func (p *pluginState) viewCfgLocked() Config {
	secrets, credSrc, complete := p.viewStateLocked()
	if !complete {
		return withheldCfg(p.cfg)
	}
	if !p.sensVerified {
		// Unverified: identity maps
		return redactCfgS(unverifiedIdentityCfg(p.cfg), secrets, credSrc)
	}
	return redactCfgS(p.cfg, secrets, credSrc)
}

// unverifiedIdentityCfg drops
func unverifiedIdentityCfg(cfg Config) Config {
	out := withheldCfg(cfg)
	out.UpstreamModelsPath = ""
	return out
}
func withheldCfg(cfg Config) Config {
	out := cfg
	out.ConfigPath = ""
	out.APIKey = "***"
	out.APIKeys = nil
	out.UpstreamModelsPath = ""
	out.Providers = nil
	out.ModelsPaths = nil
	return out
}

// viewSecretsLocked unions
func (p *pluginState) viewSecretsLocked() []string {
	secrets, _, _ := p.viewStateLocked()
	return secrets
}
func (p *pluginState) viewStateLocked() ([]string, []string, bool) {
	secrets := append(cfgCredForms(p.cfg), cfgPathForms(p.cfg)...)
	// Credential-source forms
	credSrc := cfgCredForms(p.cfg)
	if cfgFormsOverflow(p.cfg) {
		return secrets, credSrc, false
	}
	probe := newSens()
	probe.add(secrets...)
	if probe.overflowed() {
		return secrets, credSrc, false
	}
	if p.sensNow != nil {
		if p.sensNow.overflowed() || p.sensNow.incompleteState() {
			return secrets, credSrc, false
		}
		// Combined union must ALSO
		probe.add(p.sensNow.list()...)
		if probe.overflowed() {
			return secrets, credSrc, false
		}
		secrets = append(secrets, p.sensNow.list()...)
		credSrc = append(credSrc, p.sensNow.list()...)
	}
	if p.sensRun != nil {
		if p.sensRun.overflowed() || p.sensRun.incompleteState() {
			return secrets, credSrc, false
		}
		probe.add(p.sensRun.list()...)
		if probe.overflowed() {
			return secrets, credSrc, false
		}
		secrets = append(secrets, p.sensRun.list()...)
		credSrc = append(credSrc, p.sensRun.list()...)
	}
	return secrets, credSrc, true
}

// cfgFormsOverflow reports
func cfgFormsOverflow(cfg Config) bool {
	for _, mp := range cfg.ModelsPaths {
		if _, over := urlSecFlag(mp); over {
			return true
		}
	}
	if _, over := urlSecFlag(cfg.UpstreamModelsPath); over {
		return true
	}
	return false
}
func barePathTok(p string) bool {
	return !strings.ContainsAny(p, "/?#")
}
func yamlFieldName(field reflect.StructField) string {
	tag := field.Tag.Get("yaml")
	if tag == "" || tag == "-" {
		return ""
	}
	name, _, _ := strings.Cut(tag, ",")
	return name
}
func knownYAMLKeys() map[string]bool {
	out := map[string]bool{}
	typ := reflect.TypeOf(Config{})
	for i := 0; i < typ.NumField(); i++ {
		if name := yamlFieldName(typ.Field(i)); name != "" {
			out[name] = true
		}
	}
	return out
}
func redactYAML(raw []byte) string {
	cfg, errParse := parseConfig(raw)
	if errParse != nil {
		return "<unparseable plugin config>"
	}
	return marshalView(cfg)
}
func (p *pluginState) redactYAML() string {
	cfg, errParse := parseConfig(p.configYAML)
	if errParse != nil {
		return "<unparseable plugin config>"
	}
	secrets, credSrc, complete := p.viewStateLocked()
	if !complete {
		// Fail closed: render only
		return marshalViewS(withheldCfg(cfg), nil)
	}
	if !p.sensVerified {
		return marshalViewS(unverifiedIdentityCfg(cfg), secrets, credSrc)
	}
	return marshalViewS(cfg, secrets, credSrc)
}
func marshalView(cfg Config) string {
	return marshalViewS(cfg, nil)
}
func marshalViewS(cfg Config, extra []string, credSrc ...[]string) string {
	view := map[string]any{}
	secrets := append(append(cfgCredForms(cfg), cfgPathForms(cfg)...), extra...)
	if cfg.ConfigPath != "" {
		// Display value only:
		view["config_path"] = scrubScalar(filepath.Dir(cfg.ConfigPath), secrets)
	}
	if len(cfg.Providers) > 0 {
		names := make([]string, 0, len(cfg.Providers))
		for _, name := range cfg.Providers {
			names = append(names, maskViewName(name, secrets))
		}
		view["providers"] = names
	}
	if cfg.IncludeDisabled {
		view["include_disabled"] = true
	}
	if cfg.Mode != "" {
		view["mode"] = cfg.Mode
	}
	if len(cfg.Fields) > 0 {
		view["fields"] = cfg.Fields
	}
	if len(cfg.OverwriteFields) > 0 {
		view["overwrite_fields"] = cfg.OverwriteFields
	}
	view["sync_on_start"] = cfg.SyncOnStart
	if cfg.DryRunOnStart {
		view["dry_run_on_start"] = true
	}
	if cfg.IntervalMinutes > 0 {
		view["interval_minutes"] = cfg.IntervalMinutes
	}
	if cfg.TimeoutSeconds > 0 {
		view["timeout_seconds"] = cfg.TimeoutSeconds
	}
	if cfg.BackupKeep > 0 {
		view["backup_keep"] = cfg.BackupKeep
	}
	if cfg.APIKey != "" {
		view["api_key"] = "***"
	}
	if len(cfg.APIKeys) > 0 {
		keys := make(map[string]string, len(cfg.APIKeys))
		for name := range cfg.APIKeys {
			keys[maskViewName(name, secrets)] = "***"
		}
		view["api_keys"] = keys
	}
	if cfg.UpstreamModelsPath != "" {
		src := cfgCredForms(cfg)
		if len(credSrc) > 0 {
			src = credSrc[0]
		}
		view["upstream_models_path"] = redactPathKnown(cfg.UpstreamModelsPath, src, secrets)
	}
	if len(cfg.ModelsPaths) > 0 {
		src := cfgCredForms(cfg)
		if len(credSrc) > 0 {
			src = credSrc[0]
		}
		paths := make(map[string]string, len(cfg.ModelsPaths))
		for name, value := range cfg.ModelsPaths {
			paths[maskViewName(name, secrets)] = redactPathKnown(value, src, secrets)
		}
		view["models_paths"] = paths
	}
	allowed := knownYAMLKeys()
	for k := range view {
		if !allowed[k] {
			delete(view, k)
		}
	}
	out, errM := yaml.Marshal(view)
	if errM != nil {
		return "<redaction failed>"
	}
	return string(out)
}
func redactCfg(cfg Config) Config {
	return redactCfgS(cfg, append(cfgCredForms(cfg), cfgPathForms(cfg)...), cfgCredForms(cfg))
}

func redactPathKnown(p string, credForms []string, allForms ...[]string) string {
	// Complete-path credential
	if p != "" {
		cleanP := strings.TrimSuffix(p, "/")
		decP := decodedTerminal(p)
		decClean := decodedTerminal(cleanP)
		for _, s := range credForms {
			if s == p || s == cleanP || decodedTerminal(s) == cleanP || decP == s || decClean == s || decClean == decodedTerminal(s) {
				return "***"
			}
		}
	}
	secrets := credForms
	if len(allForms) > 0 {
		secrets = allForms[0]
	}
	// Complete raw/decoded path containment BEFORE segment
	// rendering: a credential spanning several visible segments
	// would otherwise survive per-segment masking. (Hits already
	// present in the raw path are the path's own shape and are
	// judged after masking below.)
	if p != "" {
		pathSpellings := decodedSpellings(p)
		for _, s := range secrets {
			if s == "" || strings.Contains(p, s) {
				continue
			}
			if !credFormHit(pathSpellings, s) || credFormHit([]string{p}, s) {
				continue
			}
			// Within one segment (after decoding)? Per-segment
			// masking suffices; spanning segments → mask wholly.
			inSeg := false
			for _, seg := range strings.Split(p, "/") {
				if seg != "" && credFormHit(decodedSpellings(seg), s) {
					inSeg = true
					break
				}
			}
			if !inSeg {
				return "***"
			}
		}
	}
	out := redactPath(p)
	if p == "" {
		return out
	}
	forms := make([]string, 0, len(secrets))
	for _, s := range secrets {
		// Never treat the configured
		if s == p || strings.TrimSpace(s) == p {
			continue
		}
		forms = append(forms, s)
		if dec := decodedTerminal(s); dec != s && dec != "" && dec != p {
			forms = append(forms, dec)
		}
	}
	for _, f := range forms {
		if f != "" {
			out = strings.ReplaceAll(out, f, "***")
		}
	}
	knownSet := map[string]bool{}
	for _, f := range forms {
		knownSet[f] = true
	}
	parts := strings.Split(out, "/")
	for i, seg := range parts {
		if seg == "" {
			continue
		}
		// Positive credential match (raw or percent-encoded:
		// decoded substring containment, not just equality).
		for _, f := range forms {
			if f != "" && containsCredSpelling(seg, f) {
				parts[i] = "***"
				break
			}
		}
	}
	out = strings.Join(parts, "/")
	// Post-mask guarantee: if any credential (in any spelling) is
	// still recoverable from the rendered path, mask it wholly.
	// Slashless forms already present in the original path are its
	// own shape (host, "v1", "models"), not leaked credentials.
	outSpellings := decodedSpellings(out)
	for _, s := range secrets {
		if s == "" || s == p || s == strings.TrimSuffix(p, "/") {
			continue
		}
		if strings.Contains(p, s) && !strings.Contains(s, "/") {
			continue
		}
		if credFormHit(outSpellings, s) {
			return "***"
		}
	}
	return out
}
func redactCfgS(cfg Config, secrets []string, credSrc ...[]string) Config {
	out := cfg
	if len(credSrc) == 0 {
		credSrc = [][]string{cfgCredForms(cfg)}
	}
	if len(secrets) == 0 {
		secrets = append(cfgCredForms(cfg), cfgPathForms(cfg)...)
	}
	// Display copy only: scrubbed
	out.ConfigPath = scrubScalar(out.ConfigPath, secrets)
	if out.APIKey != "" {
		out.APIKey = "***"
	}
	if len(cfg.APIKeys) > 0 {
		out.APIKeys = make(map[string]string, len(cfg.APIKeys))
		for name := range cfg.APIKeys {
			out.APIKeys[maskViewName(name, secrets)] = "***"
		}
	}
	out.UpstreamModelsPath = redactPathKnown(out.UpstreamModelsPath, credSrc[0], secrets)
	if len(cfg.Providers) > 0 {
		out.Providers = make([]string, 0, len(cfg.Providers))
		for _, name := range cfg.Providers {
			out.Providers = append(out.Providers, maskViewName(name, secrets))
		}
	}
	if len(cfg.ModelsPaths) > 0 {
		out.ModelsPaths = make(map[string]string, len(cfg.ModelsPaths))
		for name, value := range cfg.ModelsPaths {
			out.ModelsPaths[maskViewName(name, secrets)] = redactPathKnown(value, credSrc[0], secrets)
		}
	}
	return out
}
func (p *pluginState) storeRep(report *RunReport) {
	p.mu.Lock()
	var auth *sensSet
	if p.sensTrust {
		auth = p.sensRun
	}
	snap := p.sensNow
	p.mu.Unlock()
	if auth == nil && snap != nil && (snap.overflowed() || snap.incompleteState()) {
		auth = snap
	}
	if auth == nil {
		auth = p.sensRun
	}
	p.storeRepWith(report, auth)
}

func (p *pluginState) storeRepWith(report *RunReport, authority *sensSet) {
	cp := deepCopyReport(report)
	p.mu.Lock()
	set := p.sensNow
	runSet := p.sensRun
	p.mu.Unlock()
	// Withholding authority:
	if authority == nil {
		authority = runSet
		// Pre-trust: inherited
		if !p.sensTrust && set != nil && (set.overflowed() || set.incompleteState()) {
			authority = set
		}
	}
	if authority == nil {
		authority = set
	}
	if authority != nil {
		if authority.overflowed() || authority.incompleteState() {
			// An incomplete masking set
			cp.Providers = nil
			cp.Warnings = nil
			cp.ConfigPath = ""
			cp.Backup = ""
			if authority.incompleteState() && !authority.overflowed() {
				cp.Error = "credential harvesting incomplete; diagnostics withheld"
			} else {
				cp.Error = "credential set exceeded safe limits; diagnostics withheld"
			}
			cp.OK = false
		} else {
			forms := set.list()
			if runSet != nil {
				forms = append(forms, runSet.list()...)
			}
			maskReport(cp, forms)
			_ = forms
		}
	}
	p.mu.Lock()
	p.last = cp
	p.mu.Unlock()
}
func cloneReportValue(v any) any {
	switch t := v.(type) {
	case []string:
		return append([]string(nil), t...)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = cloneReportValue(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = cloneReportValue(e)
		}
		return out
	default:
		return v
	}
}
func deepCopyReport(report *RunReport) *RunReport {
	if report == nil {
		return nil
	}
	cp := *report
	cp.Mismatch = append([]string(nil), report.Mismatch...)
	cp.Fields = append([]string(nil), report.Fields...)
	cp.Warnings = append([]string(nil), report.Warnings...)
	cp.Providers = make([]ProviderReport, len(report.Providers))
	for i, pr := range report.Providers {
		pc := pr
		pc.Unmatched = append([]string(nil), pr.Unmatched...)
		pc.BareEntries = append([]string(nil), pr.BareEntries...)
		pc.Changes = make([]ModelChange, len(pr.Changes))
		for j, ch := range pr.Changes {
			cc := ch
			cc.Fields = make([]FieldChange, len(ch.Fields))
			for k, fc := range ch.Fields {
				fc2 := fc
				fc2.Before = cloneReportValue(fc.Before)
				fc2.After = cloneReportValue(fc.After)
				cc.Fields[k] = fc2
			}
			pc.Changes[j] = cc
		}
		cp.Providers[i] = pc
	}
	return &cp
}

// scrubAny masks credential
func scrubAny(v any, secrets []string) any {
	switch typed := v.(type) {
	case string:
		return scrubScalar(typed, secrets)
	case []string:
		out := make([]string, len(typed))
		for i, s := range typed {
			out[i] = scrubScalar(s, secrets)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = scrubAny(item, secrets)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			out[scrubScalar(k, secrets)] = scrubAny(val, secrets)
		}
		return out
	case int64:
		if numericForms(secrets)[strconv.FormatInt(typed, 10)] {
			return "***"
		}
	case int:
		if numericForms(secrets)[strconv.Itoa(typed)] {
			return "***"
		}
	case float64:
		if numericForms(secrets)[strconv.FormatFloat(typed, 'f', -1, 64)] {
			return "***"
		}
	}
	return v
}

// maskRun sanitizes every
func (p *pluginState) maskRun(report *RunReport) {
	if report == nil {
		return
	}
	p.mu.Lock()
	set := p.sensNow
	runSet := p.sensRun
	p.mu.Unlock()
	if set == nil {
		return
	}
	authority := runSet
	if authority == nil {
		authority = set
	}
	if !p.sensTrust && set != nil && (set.overflowed() || set.incompleteState()) {
		authority = set
	}
	if authority != nil && (authority.overflowed() || authority.incompleteState()) {
		report.Providers = nil
		report.Warnings = nil
		report.ConfigPath = ""
		report.Backup = ""
		if authority.incompleteState() && !authority.overflowed() {
			report.Error = "credential harvesting incomplete; diagnostics withheld"
		} else {
			report.Error = "credential set exceeded safe limits; diagnostics withheld"
		}
		report.OK = false
		return
	}
	forms := set.list()
	if runSet != nil {
		forms = append(forms, runSet.list()...)
	}
	maskReport(report, forms)
}

// maskReport removes harvested
func maskReport(report *RunReport, secrets []string) {
	if report == nil || len(secrets) == 0 {
		return
	}
	report.Error = scrubScalar(report.Error, secrets)
	report.ConfigPath = scrubScalar(report.ConfigPath, secrets)
	report.Backup = scrubScalar(report.Backup, secrets)
	// verbatim, never free-text
	for i := range report.Providers {
		pr := &report.Providers[i]
		pr.Name = scrubScalar(pr.Name, secrets)
		pr.Endpoint = redactPathKnown(pr.Endpoint, secrets)
		pr.Skipped = scrubScalar(pr.Skipped, secrets)
		pr.UpstreamErr = scrubScalar(pr.UpstreamErr, secrets)
		for j := range pr.BareEntries {
			pr.BareEntries[j] = scrubScalar(pr.BareEntries[j], secrets)
		}
		for j := range pr.Unmatched {
			pr.Unmatched[j] = scrubScalar(pr.Unmatched[j], secrets)
		}
		for j := range pr.Changes {
			ch := &pr.Changes[j]
			ch.Name = scrubScalar(ch.Name, secrets)
			ch.Alias = scrubScalar(ch.Alias, secrets)
			for k := range ch.Fields {
				ch.Fields[k].Before = scrubAny(ch.Fields[k].Before, secrets)
				ch.Fields[k].After = scrubAny(ch.Fields[k].After, secrets)
			}
		}
	}
	for i := range report.Warnings {
		report.Warnings[i] = scrubScalar(report.Warnings[i], secrets)
	}
}
func jsonResp(status int, payload any) (pluginapi.ManagementResponse, error) {
	body, errM := json.Marshal(payload)
	if errM != nil {
		body = []byte(fmt.Sprintf(`{"ok":false,"error":%q}`, errM.Error()))
		status = 500
	}
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    map[string][]string{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       body,
	}, nil
}
func (p *pluginState) startBg() {
	intervalMin := p.cfg.IntervalMinutes
	if intervalMin < 0 {
		intervalMin = 0
	}
	if intervalMin > maxIntervalMin {
		intervalMin = maxIntervalMin
	}
	interval := time.Duration(intervalMin) * time.Minute
	stop := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	activeBg.Lock()
	stopBgLocked()
	if !p.cfg.SyncOnStart && interval <= 0 {
		activeBg.Unlock()
		cancel()
		return
	}
	activeBg.stop = stop
	activeBg.done.Add(1)
	activeBg.Unlock()
	go func() {
		defer activeBg.done.Done()
		defer cancel()
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		}()
		if p.cfg.SyncOnStart {
			select {
			case <-ctx.Done():
				return
			case <-time.After(startD):
			}
			if path, err := resPath(p.cfg.ConfigPath); err == nil && causedByOwnWrite(path) {
				fmt.Println("[model-transparency] startup sync skipped: config reload was caused by the plugin's own write")
			} else {
				p.backgroundSync(ctx, p.cfg.DryRunOnStart)
			}
		}
		if interval <= 0 {
			return
		}
		tickerCh, stopTicker := newBgTicker(interval)
		defer stopTicker()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tickerCh:
				p.backgroundSync(ctx, false)
			}
		}
	}()
}

type ownWriteRec struct {
	path string
	hash string
}

var ownHash = struct {
	sync.Mutex
	rec ownWriteRec
}{}

func canonicalPath(p string) string {
	if abs, errAbs := filepath.Abs(p); errAbs == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if resolved, errRes := filepath.EvalSymlinks(p); errRes == nil {
		p = resolved
	}
	return p
}
func noteOwnWrite(path, hash string) {
	ownHash.Lock()
	ownHash.rec = ownWriteRec{path: canonicalPath(path), hash: hash}
	ownHash.Unlock()
}
func causedByOwnWrite(path string) bool {
	ownHash.Lock()
	rec := ownHash.rec
	ownHash.Unlock()
	if rec.hash == "" || path == "" || canonicalPath(path) != rec.path {
		return false
	}
	raw, err := readRegularFile(path)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != rec.hash {
		return false
	}
	ownHash.Lock()
	if ownHash.rec == rec {
		ownHash.rec = ownWriteRec{}
	}
	ownHash.Unlock()
	return true
}
func (p *pluginState) backgroundSync(parent context.Context, dryRun bool) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	report, errRun := p.runSync(ctx, syncOpts{DryRun: dryRun})
	_ = errRun
	if parent.Err() != nil {
		return
	}
	logReport(report)
}
func logReport(report *RunReport) {
	if report == nil {
		fmt.Println("[model-transparency] sync finished without a report")
		return
	}
	parts := make([]string, 0, len(report.Providers))
	if report.WriteOutcome != "" {
		parts = append(parts, "write_outcome="+report.WriteOutcome)
	}
	for _, provider := range report.Providers {
		detail := provider.Name + ":matched=" + strconv.Itoa(provider.Matched) + "/" + strconv.Itoa(provider.Configured)
		if provider.Changed > 0 {
			detail += ",changed=" + strconv.Itoa(provider.Changed)
		}
		if provider.Skipped != "" {
			detail += ",skipped=" + provider.Skipped
		}
		if provider.UpstreamErr != "" {
			detail += ",error=" + provider.UpstreamErr
		}
		parts = append(parts, detail)
	}
	fmt.Printf("[model-transparency] dry_run=%t ok=%t written=%t changed_fields=%d providers=[%s] error=%q warnings=%q\n",
		report.DryRun, report.OK, report.Written, report.ChangedFields,
		strings.Join(parts, " | "), report.Error, strings.Join(report.Warnings, "; "))
}
