package main

import (
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	defaultTimeoutSec = 20
	maxTimeoutSec     = 600
	maxIntervalMin    = 1440
	defaultBackupKeep = 10
	defUpDir          = "/v1/models"
)

var allF = []string{"display-name", "max-context-length", "input-modalities", "output-modalities", "thinking"}

func foldName(s string) string {
	return strings.Map(func(r rune) rune {
		min := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < min {
				min = f
			}
		}
		return min
	}, strings.TrimSpace(s))
}

type Config struct {
	ConfigPath         string            `yaml:"config_path"`
	Providers          []string          `yaml:"providers"`
	IncludeDisabled    bool              `yaml:"include_disabled"`
	Mode               string            `yaml:"mode"`
	Fields             []string          `yaml:"fields"`
	OverwriteFields    []string          `yaml:"overwrite_fields"`
	TimeoutSeconds     int               `yaml:"timeout_seconds"`
	BackupKeep         int               `yaml:"backup_keep"`
	SyncOnStart        bool              `yaml:"sync_on_start"`
	DryRunOnStart      bool              `yaml:"dry_run_on_start"`
	IntervalMinutes    int               `yaml:"interval_minutes"`
	InterceptResponses bool              `yaml:"intercept_responses"`
	APIKey             string            `yaml:"api_key"`
	APIKeys            map[string]string `yaml:"api_keys"`
	UpstreamModelsPath string            `yaml:"upstream_models_path"`
	ModelsPaths        map[string]string `yaml:"models_paths"`
}

func sanitizeYAMLError(err error) string {
	var typeErr *yaml.TypeError
	if errors.As(err, &typeErr) && len(typeErr.Errors) > 0 {
		return fmt.Sprintf("type error at line %d", yamlErrLine(typeErr.Errors[0]))
	}
	msg := err.Error()
	line := 0
	if idx := strings.Index(msg, "line "); idx >= 0 {
		rest := msg[idx+5:]
		end := 0
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}
		if end > 0 {
			line, _ = strconv.Atoi(rest[:end])
		}
	}
	if line > 0 {
		return fmt.Sprintf("invalid config at line %d", line)
	}
	return "invalid config"
}
func yamlErrLine(msg string) int {
	idx := strings.Index(msg, "line ")
	if idx < 0 {
		return 0
	}
	rest := msg[idx+5:]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	line, _ := strconv.Atoi(rest[:end])
	return line
}

func rejectAliasRootKeys(raw []byte) error {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return err
	}
	doc := docRootCfg(&root)
	if doc == nil || doc.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(doc.Content); i += 2 {
		k := doc.Content[i]
		// Canonical STRING-tagged
		if k == nil || k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
			return fmt.Errorf("config: root keys must be plain scalars")
		}
	}
	return nil
}
func docRootCfg(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return nil
		}
		return n.Content[0]
	}
	return n
}
func validateStringSeqNodes(raw []byte) error {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return err
	}
	doc := docRoot(&root)
	if doc == nil || doc.Kind != yaml.MappingNode {
		return nil
	}
	for _, key := range []string{"providers", "fields", "overwrite_fields"} {
		node, unresolved := mapLkState(doc, key)
		if unresolved {
			return fmt.Errorf("%s: unresolved selection policy", key)
		}
		if node == nil {
			continue
		}
		node = derefNode(node)
		if node.Kind != yaml.SequenceNode {
			// A PRESENT selection
			if node.Tag == "!!null" || node.Kind == yaml.ScalarNode {
				return fmt.Errorf("%s: selection must be a sequence", key)
			}
			continue
		}
		for _, el := range node.Content {
			elD := derefNode(el)
			if elD == nil || elD.Kind != yaml.ScalarNode || elD.Tag == "!!null" {
				return fmt.Errorf("%s: entries must be non-null scalars", key)
			}
		}
	}
	return nil
}
func validateOverrideMapKeys(raw []byte) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return err
	}
	rootMap := derefNode(&root)
	if rootMap != nil && rootMap.Kind == yaml.DocumentNode && len(rootMap.Content) > 0 {
		rootMap = derefNode(rootMap.Content[0])
	}
	if rootMap == nil || rootMap.Kind != yaml.MappingNode {
		return nil
	}
	for _, field := range []string{"api_keys", "models_paths"} {
		v, _ := mapLkState(rootMap, field)
		v = derefNode(v)
		if v == nil {
			continue
		}
		if v.Kind != yaml.MappingNode {
			return fmt.Errorf("%s: must be a mapping", field)
		}
		seen := map[string]bool{}
		for i := 0; i+1 < len(v.Content); i += 2 {
			k := v.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || isMergeKey(k) {
				return fmt.Errorf("%s: provider keys must be plain strings", field)
			}
			name := strings.TrimSpace(k.Value)
			if name == "" {
				return fmt.Errorf("%s: provider name must be non-empty", field)
			}
			folded := foldName(name)
			if seen[folded] {
				return fmt.Errorf("%s: duplicate provider name", field)
			}
			seen[folded] = true
		}
	}
	return nil
}
func parseConfig(raw []byte) (Config, error) {
	if err := rejectAliasRootKeys(raw); err != nil {
		return Config{}, fmt.Errorf("parse plugin config: %s", sanitizeYAMLError(err))
	}
	if err := validateStringSeqNodes(raw); err != nil {
		return Config{}, fmt.Errorf("parse plugin config: %s", sanitizeYAMLError(err))
	}
	if err := validateOverrideMapKeys(raw); err != nil {
		return Config{}, fmt.Errorf("parse plugin config: %w", err)
	}
	cfg := Config{SyncOnStart: true}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			// yaml errors can quote the
			return Config{}, fmt.Errorf("parse plugin config: %s", sanitizeYAMLError(err))
		}
	}
	cfg.ConfigPath = strings.TrimSpace(cfg.ConfigPath)
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	switch cfg.Mode {
	case "", "missing":
		cfg.Mode = "missing"
	case "always", "overwrite", "refresh":
		cfg.Mode = "always"
	default:
		return Config{}, fmt.Errorf("invalid mode: want missing or always")
	}
	fields, errFields := normalizeFields(cfg.Fields)
	if errFields != nil {
		return Config{}, fmt.Errorf("fields: %w", errFields)
	}
	cfg.Fields = fields
	if len(cfg.OverwriteFields) > 0 {
		normalized, errOverwrite := normalizeFields(cfg.OverwriteFields)
		if errOverwrite != nil {
			return Config{}, fmt.Errorf("overwrite_fields: %w", errOverwrite)
		}
		filtered := make([]string, 0, len(normalized))
		for _, field := range normalized {
			if cfg.hasField(field) {
				filtered = append(filtered, field)
			}
		}
		cfg.OverwriteFields = filtered
	} else {
		cfg.OverwriteFields = nil
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = defaultTimeoutSec
	}
	if cfg.TimeoutSeconds > maxTimeoutSec {
		cfg.TimeoutSeconds = maxTimeoutSec
	}
	if cfg.BackupKeep <= 0 {
		cfg.BackupKeep = defaultBackupKeep
	}
	if cfg.IntervalMinutes < 0 {
		cfg.IntervalMinutes = 0
	}
	if cfg.IntervalMinutes > maxIntervalMin {
		cfg.IntervalMinutes = maxIntervalMin
	}
	if strings.TrimSpace(cfg.UpstreamModelsPath) == "" {
		cfg.UpstreamModelsPath = defUpDir
	}
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	for i := range cfg.Providers {
		cfg.Providers[i] = strings.TrimSpace(cfg.Providers[i])
	}
	keys := make(map[string]string, len(cfg.APIKeys)+1)
	seenKeyNames := map[string]string{}
	for name, key := range cfg.APIKeys {
		name, key = strings.TrimSpace(name), strings.TrimSpace(key)
		if name == "" || key == "" {
			return Config{}, fmt.Errorf("api_keys: entries need a provider name and a key")
		}
		if prev, dup := seenKeyNames[foldName(name)]; dup {
			_ = prev
			// Never interpolate the
			return Config{}, fmt.Errorf("api_keys: duplicate provider name (case-insensitive; %d entries)", 2)
		}
		seenKeyNames[foldName(name)] = name
		keys[name] = key
	}
	if cfg.APIKey != "" {
		if len(cfg.Providers) != 1 || cfg.Providers[0] == "" {
			return Config{}, fmt.Errorf("api_key must be scoped to one provider; use api_keys instead")
		}
		foldCovered := false
		for name := range keys {
			if foldName(name) == foldName(cfg.Providers[0]) {
				foldCovered = true
				break
			}
		}
		if !foldCovered {
			keys[cfg.Providers[0]] = cfg.APIKey
		}
	}
	if pathCredKnown(cfg.UpstreamModelsPath, cfgCredForms(cfg)) && (len(cfg.Providers) != 1 || cfg.Providers[0] == "") {
		return Config{}, fmt.Errorf("credential-bearing upstream_models_path must be scoped to one provider; use models_paths instead")
	}
	seenPathNames := map[string]string{}
	trimmedPaths := make(map[string]string, len(cfg.ModelsPaths))
	for name, path := range cfg.ModelsPaths {
		name = strings.TrimSpace(name)
		if name == "" {
			return Config{}, fmt.Errorf("models_paths: entries need a provider name")
		}
		if _, dup := seenPathNames[foldName(name)]; dup {
			return Config{}, fmt.Errorf("models_paths: duplicate provider name (case-insensitive; %d entries)", 2)
		}
		seenPathNames[foldName(name)] = name
		trimmedPaths[name] = path
	}
	cfg.ModelsPaths = trimmedPaths
	if aliasKeyedSensitive(raw) {
		return Config{}, fmt.Errorf("api_keys/models_paths entries must use plain scalar names")
	}
	cfg.APIKeys = keys
	return cfg, nil
}

func aliasKeyedSensitive(raw []byte) bool {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return false
	}
	doc := docRoot(&root)
	if doc == nil || doc.Kind != yaml.MappingNode {
		return false
	}
	for _, name := range []string{"api_keys", "models_paths", "api_key", "providers", "upstream_models_path", "config_path"} {
		node, unresolved := mapLkState(doc, name)
		if unresolved {
			return true
		}
		if node == nil {
			continue
		}
		if hasAliasNode(node, 0) {
			return true
		}
	}
	if apiKeys := mapLk(doc, "api-keys"); apiKeys != nil {
		if hasAliasNode(apiKeys, 0) {
			return true
		}
	}
	if rootProv := mapLk(doc, "openai-compatibility"); rootProv != nil {
		if hasAliasNode(rootProv, 0) {
			return true
		}
	}
	// Provenance escape: a
	sensitiveAnchors := map[string]bool{}
	var collectAnchors func(n *yaml.Node, depth int)
	collectAnchors = func(n *yaml.Node, depth int) {
		if n == nil || depth > 32 {
			return
		}
		if n.Anchor != "" {
			sensitiveAnchors[n.Anchor] = true
		}
		for _, c := range n.Content {
			collectAnchors(c, depth+1)
		}
	}
	for _, name := range []string{"api_keys", "models_paths", "api_key", "upstream_models_path", "api-keys", "openai-compatibility"} {
		if node := mapLk(doc, name); node != nil {
			collectAnchors(node, 0)
		}
	}
	if len(sensitiveAnchors) > 0 {
		escaped := false
		var scan func(n *yaml.Node, depth int)
		scan = func(n *yaml.Node, depth int) {
			if n == nil || depth > 32 || escaped {
				return
			}
			if n.Kind == yaml.AliasNode && n.Alias != nil && sensitiveAnchors[n.Alias.Anchor] {
				escaped = true
				return
			}
			for _, c := range n.Content {
				scan(c, depth+1)
			}
		}
		scan(doc, 0)
		if escaped {
			return true
		}
	}
	return false
}
func hasAliasNode(n *yaml.Node, depth int) bool {
	if n == nil || depth > 24 {
		return n != nil && depth > 24
	}
	if n.Kind == yaml.AliasNode {
		return true
	}
	if n.Alias != nil {
		return true
	}
	for _, child := range n.Content {
		if hasAliasNode(child, depth+1) {
			return true
		}
	}
	return false
}
func docPathNames(doc *cfgDoc) error {
	if doc == nil {
		return nil
	}
	root := docRoot(doc.doc)
	if root == nil || root.Kind != yaml.MappingNode {
		return nil
	}
	node, unresolved := mapLkState(root, "models_paths")
	if unresolved {
		return fmt.Errorf("models_paths: policy lookup unresolved")
	}
	if node == nil {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("models_paths: entries need plain scalar provider names")
	}
	seenExact := map[string]bool{}
	seenFolded := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := node.Content[i]
		if k == nil || k.Kind != yaml.ScalarNode {
			return fmt.Errorf("models_paths: entries need plain scalar provider names")
		}
		if isMergeKey(k) || k.Value == "<<" {
			// Merge directives cannot
			return fmt.Errorf("models_paths: entries need plain scalar provider names")
		}
		name := strings.TrimSpace(k.Value)
		if name == "" {
			return fmt.Errorf("models_paths: entries need a provider name")
		}
		if seenExact[name] || seenFolded[foldName(name)] {
			return fmt.Errorf("models_paths: duplicate provider name (case-insensitive; %d entries)", 2)
		}
		seenExact[name] = true
		seenFolded[foldName(name)] = true
	}
	return nil
}
func validatePathNames(paths map[string]string) error {
	seen := map[string]bool{}
	for name := range paths {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return fmt.Errorf("models_paths: entries need a provider name")
		}
		if seen[foldName(trimmed)] {
			return fmt.Errorf("models_paths: duplicate provider name (case-insensitive; %d entries)", 2)
		}
		seen[foldName(trimmed)] = true
	}
	return nil
}
func (c Config) keyOverride(provider string) string {
	for name, key := range c.APIKeys {
		if strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(provider)) {
			return key
		}
	}
	return ""
}
func normalizeFields(fields []string) ([]string, error) {
	if len(fields) == 0 {
		return append([]string(nil), allF...), nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(fields))
	unknownCount := 0
	for _, item := range fields {
		name := strings.ToLower(strings.TrimSpace(item))
		if !containsStr(allF, name) {
			// Never interpolate the
			unknownCount++
			continue
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if unknownCount > 0 {
		return nil, fmt.Errorf("unknown field name(s): %d invalid; valid: %s", unknownCount, strings.Join(allF, ", "))
	}
	return out, nil
}
func (c Config) withDefaults() Config {
	c.ConfigPath = strings.TrimSpace(c.ConfigPath)
	if strings.TrimSpace(c.Mode) == "" {
		c.Mode = "missing"
	}
	if len(c.Fields) == 0 {
		c.Fields = append([]string(nil), allF...)
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = defaultTimeoutSec
	}
	if c.TimeoutSeconds > maxTimeoutSec {
		c.TimeoutSeconds = maxTimeoutSec
	}
	if c.IntervalMinutes > maxIntervalMin {
		c.IntervalMinutes = maxIntervalMin
	}
	if c.BackupKeep <= 0 {
		c.BackupKeep = defaultBackupKeep
	}
	if strings.TrimSpace(c.UpstreamModelsPath) == "" {
		c.UpstreamModelsPath = defUpDir
	}
	return c
}
func (c Config) overwrites(field string) bool {
	if c.Mode == "always" {
		return true
	}
	for _, item := range c.OverwriteFields {
		if item == field {
			return true
		}
	}
	return false
}
func (c Config) hasField(name string) bool {
	for _, item := range c.Fields {
		if item == name {
			return true
		}
	}
	return false
}
func (c Config) wantsProv(name string) bool {
	if len(c.Providers) == 0 {
		return true
	}
	for _, item := range c.Providers {
		if strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}
func (c Config) pathCand(provider string) []string {
	for name, path := range c.ModelsPaths {
		if strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(provider)) {
			if trimmed := strings.TrimSpace(path); trimmed != "" {
				return []string{trimmed}
			}
		}
	}
	seen := map[string]bool{}
	out := make([]string, 0, 3)
	for _, candidate := range []string{c.UpstreamModelsPath, defUpDir, "/models"} {
		trimmed := strings.TrimSpace(candidate)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}
func (c Config) timeout() time.Duration {
	sec := c.TimeoutSeconds
	if sec <= 0 {
		sec = defaultTimeoutSec
	}
	if sec > maxTimeoutSec {
		sec = maxTimeoutSec
	}
	return time.Duration(sec) * time.Second
}
func resPath(configured string) (string, error) {
	configured = strings.TrimSpace(configured)
	if configured != "" {
		return configured, nil
	}
	wd, errGetwd := os.Getwd()
	if errGetwd != nil {
		return "", fmt.Errorf("cannot resolve config path: %w", errGetwd)
	}
	if fromFlag := pathArgs(os.Args[1:]); fromFlag != "" {
		if !filepath.IsAbs(fromFlag) {
			fromFlag = filepath.Join(wd, fromFlag)
		}
		return fromFlag, nil
	}
	candidate := filepath.Join(wd, "config.yaml")
	if _, errStat := os.Stat(candidate); errStat == nil {
		return candidate, nil
	}
	return "", fmt.Errorf("cannot locate CPA config.yaml in %s: set config_path", wd)
}
func pathArgs(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, hasValue := strings.Cut(arg, "=")
		if name != "-config" && name != "--config" {
			continue
		}
		if hasValue {
			return strings.TrimSpace(value)
		}
		if i+1 < len(args) {
			return strings.TrimSpace(args[i+1])
		}
	}
	return ""
}
