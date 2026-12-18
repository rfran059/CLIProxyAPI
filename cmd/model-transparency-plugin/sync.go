package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/net/http/httpproxy"
	"gopkg.in/yaml.v3"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type upModel struct {
	ID            string
	OwnedBy       string
	DisplayName   string
	ContextLength int64
	Input         []string
	Output        []string
	Reasoning     bool
	Levels        []string
}
type upList struct {
	Data    []json.RawMessage `json:"data"`
	HasMore bool              `json:"has_more"`
	LastID  string            `json:"last_id"`
}

func parseUpList(ctx context.Context, body []byte, budget int) (upList, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, errTok := dec.Token()
	if errTok != nil || tok != json.Delim('{') {
		return upList{}, errors.New("invalid upstream catalog: not an object")
	}
	var list upList
	seenData := false
	seenHasMore := false
	seenLastID := false
	for dec.More() {
		keyTok, errKey := dec.Token()
		if errKey != nil {
			return upList{}, errKey
		}
		key, _ := keyTok.(string)
		switch key {
		case "data":
			if seenData {
				return upList{}, errors.New("invalid upstream catalog: duplicate data member")
			}
			seenData = true
			list.Data = []json.RawMessage{}
			openTok, errOpen := dec.Token()
			if errOpen != nil || openTok != json.Delim('[') {
				return upList{}, errors.New("invalid upstream catalog: data is not an array")
			}
			count := 0
			for dec.More() {
				if count%512 == 0 {
					if errCtx := ctx.Err(); errCtx != nil {
						return upList{}, errCtx
					}
				}
				if budget >= 0 && count >= budget {
					return upList{}, errors.New("invalid upstream catalog: entry budget exceeded")
				}
				var raw json.RawMessage
				if errDec := dec.Decode(&raw); errDec != nil {
					return upList{}, errDec
				}
				trimmed := strings.TrimSpace(string(raw))
				if !strings.HasPrefix(trimmed, "{") {
					return upList{}, errors.New("invalid upstream catalog: entry is not an object")
				}
				var obj map[string]json.RawMessage
				if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
					return upList{}, errors.New("invalid upstream catalog: entry is not an object")
				}
				idOK := false
				for _, k := range []string{"id", "name"} {
					if v, ok := obj[k]; ok && strings.TrimSpace(jsonStr(v)) != "" {
						idOK = true
						break
					}
				}
				if !idOK {
					return upList{}, errors.New("invalid upstream catalog: entry without id or name")
				}
				list.Data = append(list.Data, raw)
				count++
			}
			if _, errClose := dec.Token(); errClose != nil {
				return upList{}, errClose
			}
		case "has_more":
			if seenHasMore {
				return upList{}, errors.New("invalid upstream catalog: duplicate has_more member")
			}
			seenHasMore = true
			var rawHM json.RawMessage
			if errDec := dec.Decode(&rawHM); errDec != nil {
				return upList{}, errDec
			}
			// Present has_more must be a
			var hm *bool
			if errDec := json.Unmarshal(rawHM, &hm); errDec != nil || hm == nil {
				return upList{}, errors.New("invalid upstream catalog: has_more is not a boolean")
			}
			list.HasMore = *hm
		case "last_id":
			if seenLastID {
				return upList{}, errors.New("invalid upstream catalog: duplicate last_id member")
			}
			seenLastID = true
			var raw json.RawMessage
			if errDec := dec.Decode(&raw); errDec != nil {
				return upList{}, errDec
			}
			list.LastID = jsonStr(raw)
		default:
			var discard json.RawMessage
			if errDec := dec.Decode(&discard); errDec != nil {
				return upList{}, errDec
			}
		}
	}
	if !seenData || list.Data == nil {
		return upList{}, errors.New("invalid upstream catalog: missing data array")
	}
	// responses never authorize
	closeTok, errCloseObj := dec.Token()
	if errCloseObj != nil || closeTok != json.Delim('}') {
		return upList{}, errors.New("invalid upstream catalog: truncated object")
	}
	if _, errEOF := dec.Token(); errEOF != io.EOF {
		return upList{}, errors.New("invalid upstream catalog: trailing content")
	}
	if list.HasMore && strings.TrimSpace(list.LastID) == "" {
		return upList{}, errors.New("invalid upstream catalog: has_more without usable cursor")
	}
	return list, nil
}
func (u upModel) valueFor(field string) any {
	switch field {
	case "display-name":
		if u.DisplayName == "" {
			return nil
		}
		return u.DisplayName
	case "max-context-length":
		if u.ContextLength <= 0 {
			return nil
		}
		return u.ContextLength
	case "input-modalities":
		if len(u.Input) == 0 {
			return nil
		}
		return append([]string(nil), u.Input...)
	case "output-modalities":
		if len(u.Output) == 0 {
			return nil
		}
		return append([]string(nil), u.Output...)
	case "thinking":
		if !u.Reasoning || len(u.Levels) == 0 {
			return nil
		}
		return append([]string(nil), u.Levels...)
	}
	return nil
}
func parseUpM(raw json.RawMessage) upModel {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return upModel{}
	}
	m := upModel{}
	m.ID = strings.TrimSpace(jsonStr(obj["id"]))
	if m.ID == "" {
		m.ID = strings.TrimSpace(jsonStr(obj["name"]))
	}
	m.OwnedBy = jsonStr(obj["owned_by"])
	m.DisplayName = jsonStr(obj["display_name"])
	if v := jsonStr(obj["display-name"]); v != "" && m.DisplayName == "" {
		m.DisplayName = v
	}
	if m.DisplayName == "" {
		if v := jsonStr(obj["name"]); v != "" && v != m.ID {
			m.DisplayName = v
		}
	}
	m.ContextLength = jsonInt(obj["context_length"])
	if m.ContextLength <= 0 {
		m.ContextLength = jsonInt(obj["context_window"])
	}
	if m.ContextLength <= 0 {
		m.ContextLength = jsonInt(obj["max_input_tokens"])
	}
	if mods, ok := obj["modalities"]; ok {
		var shape struct {
			Input  []string `json:"input"`
			Output []string `json:"output"`
		}
		if json.Unmarshal(mods, &shape) == nil {
			m.Input = cleanStrs(shape.Input)
			m.Output = cleanStrs(shape.Output)
		}
	}
	archIn, archOut := upArchModalities(obj)
	if len(m.Input) == 0 && len(archIn) > 0 {
		m.Input = archIn
	}
	if len(m.Output) == 0 && len(archOut) > 0 {
		m.Output = archOut
	}
	if len(m.Input) == 0 && jsonBool(obj["enable_vision_input"]) {
		m.Input = []string{"text", "image"}
	}
	if len(m.Input) == 0 && upVisionFlag(obj) {
		m.Input = []string{"text", "image"}
	}
	m.Reasoning = upReasoning(obj)
	m.Levels = upLevels(obj)
	return m
}

// upArchModalities reads nested gateway catalog shapes: OpenRouter-style
// architecture.input_modalities / output_modalities arrays, and the
// architecture.modality summary string. Summary grammar accepted:
// input parts joined by "+", "->", then output parts joined by "+"
// (e.g. "text+image->text"); other separators are ignored.
func upArchModalities(obj map[string]json.RawMessage) (input, output []string) {
	raw, ok := obj["architecture"]
	if !ok {
		return nil, nil
	}
	var arch map[string]json.RawMessage
	if json.Unmarshal(raw, &arch) != nil {
		return nil, nil
	}
	input = cleanStrs(jsonStrs(arch["input_modalities"]))
	output = cleanStrs(jsonStrs(arch["output_modalities"]))
	if len(input) == 0 || len(output) == 0 {
		if mod := strings.TrimSpace(jsonStr(arch["modality"])); mod != "" {
			parts := strings.SplitN(mod, "->", 2)
			if len(parts) == 2 {
				if len(input) == 0 {
					input = cleanStrs(strings.Split(parts[0], "+"))
				}
				if len(output) == 0 {
					output = cleanStrs(strings.Split(parts[1], "+"))
				}
			}
		}
	}
	return input, output
}
func upVisionFlag(obj map[string]json.RawMessage) bool {
	for _, key := range []string{
		"supports_vision",
		"vision",
		"vision_enabled",
		"supports_images",
		"supports_image_input",
		"image_input",
		"image_support",
	} {
		if jsonBool(obj[key]) {
			return true
		}
	}
	return false
}
func upReasoning(obj map[string]json.RawMessage) bool {
	declared := false
	for _, key := range []string{"reasoning", "supports_reasoning", "only_reasoning"} {
		var flag *bool
		if json.Unmarshal(obj[key], &flag) == nil && flag != nil {
			if *flag {
				return true
			}
			declared = true
		}
	}
	if !declared {
		for _, p := range jsonStrs(obj["supported_parameters"]) {
			switch strings.ToLower(strings.TrimSpace(p)) {
			case "reasoning", "include_reasoning":
				return true
			}
		}
	}
	return !declared && jsonBool(obj["enable_reason"])
}

var cpaThinkingLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

func upLevels(obj map[string]json.RawMessage) []string {
	var levels []string
	levels = append(levels, jsonStrs(obj["reasoning_levels"])...)
	if len(levels) == 0 {
		var entries []struct {
			Effort string `json:"effort"`
		}
		if rawLevels, ok := obj["supported_reasoning_levels"]; ok {
			if json.Unmarshal(rawLevels, &entries) == nil {
				for _, entry := range entries {
					levels = append(levels, entry.Effort)
				}
			}
		}
	}
	if len(levels) == 0 {
		levels = append(levels, jsonStrs(obj["reasoning_supported_efforts"])...)
	}
	levels = filterLevels(levels)
	if len(levels) == 0 && jsonBool(obj["only_reasoning"]) {
		levels = filterLevels([]string{jsonStr(obj["reasoning_effort"])})
	}
	if len(levels) == 0 {
		levels = filterLevels(jsonStrs(obj["reasoning_effort_support_list"]))
	}
	return levels
}
func filterLevels(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, item := range cleanStrs(in) {
		level := strings.ToLower(item)
		if !isCPAThinkingLevel(level) || seen[level] {
			continue
		}
		seen[level] = true
		out = append(out, level)
	}
	return out
}
func isCPAThinkingLevel(level string) bool {
	for _, allowed := range cpaThinkingLevels {
		if level == allowed {
			return true
		}
	}
	return false
}
func jsonBool(raw json.RawMessage) bool {
	var flag bool
	if len(raw) == 0 {
		return false
	}
	if json.Unmarshal(raw, &flag) == nil {
		return flag
	}
	return false
}
func jsonStr(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}
func jsonInt(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	if raw[0] == '"' {
		return 0
	}
	// Exact decimal validation
	if v, ok := exactDecimalInt(string(raw)); ok {
		return v
	}
	return 0
}

// exactDecimalInt parses a
func normalizeYAMLNumUnderscores(s string) string {
	if !strings.Contains(s, "_") {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	isDigit := func(r rune) bool { return r >= '0' && r <= '9' }
	for i, r := range runes {
		if r != '_' {
			b.WriteRune(r)
			continue
		}
		if i == 0 || i == len(runes)-1 || !isDigit(runes[i-1]) || !isDigit(runes[i+1]) {
			return ""
		}
	}
	return b.String()
}
func exactDecimalInt(tok string) (int64, bool) {
	s := strings.TrimSpace(tok)
	if s == "" || len(s) > 64 {
		return 0, false
	}
	s = normalizeYAMLNumUnderscores(s)
	if s == "" {
		return 0, false
	}
	neg := false
	if s[0] == '-' || s[0] == '+' {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return 0, false
	}
	mant := s
	exp := 0
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mant = s[:idx]
		expStr := s[idx+1:]
		if expStr == "" {
			return 0, false
		}
		expVal, errE := strconv.Atoi(expStr)
		if errE != nil || expVal > 100 || expVal < -100 {
			return 0, false
		}
		exp = expVal
	}
	intPart, fracPart := mant, ""
	if idx := strings.IndexByte(mant, '.'); idx >= 0 {
		intPart, fracPart = mant[:idx], mant[idx+1:]
	}
	if intPart == "" && fracPart == "" {
		return 0, false
	}
	for _, c := range intPart + fracPart {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		return 0, true
	}
	scale := exp - len(fracPart)
	num := new(big.Int)
	if _, ok := num.SetString(digits, 10); !ok {
		return 0, false
	}
	if scale >= 0 {
		pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
		num.Mul(num, pow)
	} else {
		den := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-scale)), nil)
		rem := new(big.Int).Mod(num, den)
		if rem.Sign() != 0 {
			return 0, false
		}
		num.Div(num, den)
	}
	if neg {
		num.Neg(num)
	}
	if !num.IsInt64() {
		return 0, false
	}
	return num.Int64(), true
}
func jsonStrs(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	if json.Unmarshal(raw, &out) == nil {
		return out
	}
	return nil
}
func cleanStrs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
func modelsURL(baseURL, modelsPath string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "", errors.New("provider base-url is empty")
	}
	parsed, errBase := url.Parse(base)
	if errBase != nil || parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", errors.New("invalid provider base-url")
	}
	if parsed.User != nil {
		return "", errors.New("invalid provider base-url: userinfo not allowed")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || parsed.RawFragment != "" ||
		strings.Contains(base, "#") || strings.Contains(base, "?") {
		return "", errors.New("invalid provider base-url: query/fragment not allowed")
	}
	if authorityShape(parsed.EscapedPath()) != "" || authorityShape(parsed.Path) != "" {
		return "", errors.New("invalid provider base-url: authority-like path")
	}
	if seg := authorityShape(modelsPath); seg != "" {
		return "", errors.New("invalid models path: authority-like segment")
	}
	path := modelsPath
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(path, "/v1/") {
		path = strings.TrimPrefix(path, "/v1")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return base + path, nil
}

type upStatusErr struct {
	Code int
	Err  error
}

var errSensOverflow = errors.New("credential harvesting overflowed its safety limit; refusing to emit unsanitized output")
var errIncompleteHarvest = errors.New("credential harvesting incomplete")
var errPathNotOwned = errors.New("credential-bearing path not owned by provider")

var errNoProviderMatched = errors.New("no provider matched the configured names")

// sensOverflowErr: fail-closed
func sensOverflowErr(raw string) error {
	return fmt.Errorf("GET %s: %w", "***", errSensOverflow)
}

func decodeErr(raw string, secs []string, why string) error {
	return fmt.Errorf("decode %s: %s", redactUSec(raw, secs...), why)
}
func (e *upStatusErr) Error() string { return e.Err.Error() }
func (e *upStatusErr) Unwrap() error { return e.Err }
func fetchU(ctx context.Context, cfg Config, baseURL string, creds []provCred, headers map[string]string, modelsPath string) ([]upModel, error) {
	runSec := newSens()
	return fetchAccum(ctx, cfg, baseURL, creds, headers, modelsPath, runSec)
}
func fetchAccum(ctx context.Context, cfg Config, baseURL string, creds []provCred, headers map[string]string, modelsPath string, runSec *sensSet, onAttempt ...func()) ([]upModel, error) {
	return fetchAccumPol(ctx, cfg, baseURL, creds, headers, modelsPath, runSec, nil, onAttempt...)
}

func fetchAccumPol(ctx context.Context, cfg Config, baseURL string, creds []provCred, headers map[string]string, modelsPath string, runSec *sensSet, policy func(string) bool, onAttempt ...func()) ([]upModel, error) {
	target, err := modelsURL(baseURL, modelsPath)
	if err != nil {
		return nil, err
	}
	extra := sensitiveForms(modelsPath)
	if len(creds) == 0 {
		creds = []provCred{{"", ""}}
	}
	for _, cred := range creds {
		accumSec(runSec, cred.apiKey)
	}
	var lastErr error
	for _, cred := range creds {
		attemptSec := newSens()
		attemptSec.addAll(runSec)
		accumSec(attemptSec, cred.apiKey)
		if resolved, errResolve := resolveProxy(cred.proxyURL, target); errResolve != nil {
			return nil, errResolve
		} else if resolved != nil {
			pf, pOver := proxyFormsFlag(resolved.String())
			accumSec(attemptSec, pf...)
			if pOver {
				attemptSec.markURLOver()
			}
		}
		if attemptSec.overflowed() {
			// Proxy harvesting overflowed:
			runSec.addAll(attemptSec)
			return nil, sensOverflowErr(target)
		}
		client, errClient := httpCliResolve(cfg, cred.proxyURL, func(u *url.URL) {
			pf, pOver := proxyFormsFlag(u.String())
			accumSec(attemptSec, pf...)
			if pOver {
				attemptSec.markURLOver()
			}
		})
		if errClient != nil {
			runSec.addAll(attemptSec)
			return nil, errClient
		}
		models, errFetch := fetchPagesPol(ctx, client, target, cred.apiKey, headers, attemptSec, policy, extra)
		runSec.addAll(attemptSec)
		for _, hook := range onAttempt {
			hook()
		}
		if errors.Is(errFetch, errSensOverflow) || runSec.overflowed() {
			// Overflow is terminal:
			return nil, sensOverflowErr(target)
		}
		if errors.Is(errFetch, errIncompleteHarvest) || runSec.incompleteState() {
			// Incomplete harvest is
			return nil, errIncompleteHarvest
		}
		if errFetch == nil {
			return models, nil
		}
		lastErr = errFetch
		var statusErr *upStatusErr
		if errors.As(errFetch, &statusErr) && (statusErr.Code == http.StatusNotFound || statusErr.Code == http.StatusMethodNotAllowed) {
			return nil, errFetch
		}
	}
	return nil, lastErr
}
func proxyForms(raw string) []string {
	forms, _ := proxyFormsFlag(raw)
	return forms
}

func proxyFormsFlag(raw string) ([]string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, true
	}
	// userinfo and port-only
	trimmed := strings.TrimSpace(raw)
	if !strings.EqualFold(trimmed, "direct") && !strings.EqualFold(trimmed, "none") && parsed.Hostname() == "" {
		return nil, true
	}
	if parsed.User == nil {
		return nil, false
	}
	out, over := urlSecFlag(raw)
	seen := map[string]bool{}
	for _, form := range out {
		seen[form] = true
	}
	if password, ok := parsed.User.Password(); ok && password != "" {
		if !seen[":"+password] {
			out = append(out, ":"+password)
		}
	}
	return out, over
}
func resolveProxy(raw, target string) (*url.URL, error) {
	return resolveProxySnap(raw, target, httpproxy.FromEnvironment())
}
func resolveProxySnap(raw, target string, cfg *httpproxy.Config) (*url.URL, error) {
	if p := strings.ToLower(strings.TrimSpace(raw)); p == "direct" || p == "none" {
		return nil, nil
	}
	if strings.TrimSpace(raw) != "" {
		parsed, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			return nil, errors.New("proxy-url: invalid URL")
		}
		if parsed.Host == "" {
			return nil, errors.New("proxy-url: no host:port")
		}
		return parsed, nil
	}
	targetURL, err := url.Parse(target)
	if err != nil || targetURL == nil {
		// Never interpolate the raw
		return nil, errors.New("proxy-url: invalid target URL")
	}
	if cfg == nil {
		cfg = httpproxy.FromEnvironment()
	}
	return cfg.ProxyFunc()(targetURL)
}

const sensMaxN = 4096
const sensMaxBytes = 262144

type sensSet struct {
	mu         sync.Mutex
	m          map[string]struct{}
	order      []string
	bytes      int
	overflow   bool
	urlOver    bool
	incomplete bool
}

func newSens() *sensSet { return &sensSet{m: map[string]struct{}{}} }
func (s *sensSet) overflowed() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overflow || s.urlOver
}
func (s *sensSet) markURLOver() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.urlOver = true
	s.mu.Unlock()
}

// markIncomplete makes harvest
func (s *sensSet) markIncomplete() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.incomplete = true
	s.mu.Unlock()
}
func (s *sensSet) incompleteState() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.incomplete
}
func (s *sensSet) add(vals ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range vals {
		if v == "" {
			continue
		}
		if _, dup := s.m[v]; dup {
			continue
		}
		if len(v) > sensMaxBytes || len(s.order) >= sensMaxN || s.bytes+len(v) > sensMaxBytes {
			s.overflow = true
			continue
		}
		s.m[v] = struct{}{}
		s.order = append(s.order, v)
		s.bytes += len(v)
	}
}
func (s *sensSet) list() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.order...)
}
func (s *sensSet) cloneWithFlags() *sensSet {
	if s == nil {
		return newSens()
	}
	out := newSens()
	out.add(s.list()...)
	s.mu.Lock()
	out.overflow = s.overflow
	out.urlOver = s.urlOver
	out.incomplete = s.incomplete
	s.mu.Unlock()
	return out
}
func (s *sensSet) addAll(o *sensSet) {
	if o == nil {
		return
	}
	if o.overflowed() {
		s.add()
		s.mu.Lock()
		s.overflow = true
		s.mu.Unlock()
	}
	if o.incompleteState() {
		s.markIncomplete()
	}
	s.add(o.list()...)
}
func accumSec(dst *sensSet, vals ...string) {
	if dst == nil {
		return
	}
	dst.add(vals...)
}
func httpCli(cfg Config, proxyURL string) (*http.Client, error) {
	return httpCliResolve(cfg, proxyURL, nil)
}
func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}
func sameOrigin(a, b *url.URL) bool {
	// ASCII canonicalization only:
	ascii := func(h string) (string, bool) {
		if h == "" {
			return "", false
		}
		for i := 0; i < len(h); i++ {
			if h[i] > 127 {
				return "", false
			}
		}
		return strings.ToLower(h), true
	}
	ca, oka := ascii(a.Hostname())
	cb, okb := ascii(b.Hostname())
	if !oka || !okb {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		ca == cb &&
		effectivePort(a) == effectivePort(b)
}
func httpCliResolve(cfg Config, proxyURL string, onProxy func(*url.URL)) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	switch strings.ToLower(strings.TrimSpace(proxyURL)) {
	case "direct", "none":
		transport.Proxy = nil
	case "":
		transport.Proxy = func(req *http.Request) (*url.URL, error) {
			resolved, errResolve := resolveProxy("", req.URL.String())
			if errResolve == nil && resolved != nil && onProxy != nil {
				onProxy(resolved)
			}
			return resolved, errResolve
		}
	default:
		parsed, err := url.Parse(proxyURL)
		if err != nil {
			return nil, errors.New("proxy-url: invalid URL")
		}
		if parsed.Host == "" {
			return nil, errors.New("proxy-url: no host:port")
		}
		if onProxy != nil {
			onProxy(parsed)
		}
		transport.Proxy = http.ProxyURL(parsed)
	}
	return &http.Client{
		Timeout:   cfg.timeout(),
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errTooManyRedirects
			}
			// SAME-ORIGIN only: scheme,
			first := via[0].URL
			if !sameOrigin(req.URL, first) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}, nil
}

func structuredForms(v string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, tok := range strings.Fields(v) {
		add(tok)
	}
	lc := strings.ToLower(v)
	for _, scheme := range []string{"bearer ", "basic ", "token ", "apikey ", "api-key "} {
		if strings.HasPrefix(lc, scheme) {
			add(strings.TrimSpace(v[len(scheme):]))
		}
	}
	for _, cand := range append([]string{v}, out...) {
		if u, p, hasColon := strings.Cut(cand, ":"); hasColon {
			add(u)
			add(p)
		}
		if dec, errD := base64.StdEncoding.DecodeString(cand); errD == nil {
			if u, p, hasColon := strings.Cut(string(dec), ":"); hasColon {
				add(u)
				add(p)
			}
		}
	}
	return out
}
func hdrForms(v string) []string {
	out := []string{v}
	seen := map[string]bool{v: true}
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	// must match the sensitive
	for _, part := range strings.Split(v, ";") {
		part = strings.TrimSpace(part)
		if _, val, hasEq := strings.Cut(part, "="); hasEq {
			val = strings.TrimSpace(val)
			add(val)
			if unq := strings.Trim(val, "\"'"); unq != val && unq != "" {
				add(unq)
			}
		}
	}
	if _, rest, ok := strings.Cut(v, " "); ok {
		add(rest)
	}
	for _, f := range strings.Fields(v) {
		add(f)
		if u, p, has := strings.Cut(f, ":"); has {
			add(u)
			add(p)
		}
		if dec, errD := base64.StdEncoding.DecodeString(f); errD == nil {
			plain := string(dec)
			add(plain)
			addParts(add, plain)
		}
	}
	return out
}
func addParts(add func(string), plain string) {
	for _, part := range strings.FieldsFunc(plain, func(r rune) bool { return r == ':' || r == ' ' }) {
		add(part)
	}
}
func fetchPg(ctx context.Context, callerClient *http.Client, target, apiKey string, headers map[string]string, extra ...[]string) ([]upModel, error) {
	runSec := newSens()
	return fetchPages(ctx, callerClient, target, apiKey, headers, runSec, extra...)
}

var finalRevalHook func()

const maxCatalogModels = 50000
const maxCatalogBytes = 64 << 20

func fetchPages(ctx context.Context, callerClient *http.Client, target, apiKey string, headers map[string]string, runSec *sensSet, extra ...[]string) ([]upModel, error) {
	return fetchPagesPol(ctx, callerClient, target, apiKey, headers, runSec, nil, extra...)
}

func fetchPagesPol(ctx context.Context, callerClient *http.Client, target, apiKey string, headers map[string]string, runSec *sensSet, policy func(string) bool, extra ...[]string) ([]upModel, error) {
	out := make([]upModel, 0, 64)
	seen := map[string]bool{}
	next := target
	genCursor := ""
	if runSec == nil {
		runSec = newSens()
	}
	for _, group := range extra {
		for _, v := range group {
			runSec.add(v)
		}
	}
	for _, value := range headers {
		for _, v := range hdrForms(value) {
			runSec.add(v)
		}
	}
	if apiKey != "" {
		runSec.add(apiKey)
	}
	usedCursors := map[string]bool{}
	catalogBytes := 0
	catalogEntries := 0
	for page := 0; page < 20; page++ {
		if errCtx := ctx.Err(); errCtx != nil {
			return nil, errCtx
		}
		if runSec.overflowed() {
			return nil, sensOverflowErr(next)
		}
		if runSec.incompleteState() {
			return nil, errIncompleteHarvest
		}
		if len(next) > maxAttribCandidate {
			// Refused BEFORE ownership parsing or harvesting.
			runSec.markIncomplete()
			return nil, errPathNotOwned
		}
		addURLSecEx(runSec, next, genCursor)
		for _, f := range pathTerminalForms(next) {
			runSec.add(f)
		}
		if runSec.overflowed() {
			return nil, sensOverflowErr(next)
		}
		// Ownership policy on EVERY outbound request (initial,
		// redirect hops via cloneHopGen, pagination via next).
		if policy != nil && !policy(next) {
			return nil, errPathNotOwned
		}
		req, errNew := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if errNew != nil {
			return nil, fmt.Errorf("GET %s: invalid request URL", redactUSec(next, runSec.list()...))
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "cpa-model-transparency/"+plugVer)
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		if apiKey != "" && req.Header.Get("Authorization") == "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		hopSec := newSens()
		harvestClient := cloneHopGen(ctx, callerClient, hopSec, genCursor, policy, runSec)
		resp, errDo := harvestClient.Do(req)
		if errDo != nil {
			runSec.addAll(hopSec)
			if runSec.overflowed() {
				return nil, sensOverflowErr(next)
			}
			if runSec.incompleteState() || hopSec.incompleteState() {
				return nil, errIncompleteHarvest
			}
			if errCtx := ctx.Err(); errCtx != nil {
				return nil, errCtx
			}
			return nil, fmt.Errorf("GET %s: %s", redactUSec(next, runSec.list()...), transErrCat(errDo))
		}
		if resp.Request != nil && resp.Request.URL != nil {
			addURLSecEx(runSec, resp.Request.URL.String(), genCursor)
		}
		runSec.addAll(hopSec)
		if runSec.overflowed() {
			_ = resp.Body.Close()
			return nil, sensOverflowErr(next)
		}
		prefixSec := runSec.list()
		pageNumForms := numericForms(prefixSec)
		body, errRead := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
		_ = resp.Body.Close()
		if errRead == nil && len(body) > 16<<20 {
			return nil, decodeErr(next, prefixSec, "upstream response too large")
		}
		if errRead != nil {
			return nil, fmt.Errorf("read %s: %s", redactUSec(next, prefixSec...), readErrCat(errRead))
		}
		catalogBytes += len(body)
		if catalogBytes > maxCatalogBytes {
			return nil, decodeErr(next, prefixSec, "upstream catalog exceeds safety limits")
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, &upStatusErr{
				Code: resp.StatusCode,
				Err:  fmt.Errorf("GET %s: HTTP %d: %s", redactUSec(next, prefixSec...), resp.StatusCode, redactSnip(ctx, body, prefixSec...)),
			}
		}
		list, errParseList := parseUpList(ctx, body, maxCatalogModels-catalogEntries)
		if errParseList != nil {
			if errors.Is(errParseList, context.Canceled) || errors.Is(errParseList, context.DeadlineExceeded) {
				return nil, errParseList
			}
			return nil, decodeErr(next, prefixSec, "invalid upstream response")
		}
		for _, raw := range list.Data {
			if errCtx := ctx.Err(); errCtx != nil {
				return nil, errCtx
			}
			catalogEntries++
			if catalogEntries > maxCatalogModels {
				return nil, decodeErr(next, prefixSec, "upstream catalog exceeds safety limits")
			}
			model := parseUpM(raw)
			scrubModelForms(&model, prefixSec, pageNumForms)
			if model.ID == "" || seen[model.ID] {
				continue
			}
			seen[model.ID] = true
			out = append(out, model)
		}
		if !list.HasMore {
			break
		}
		rawCursor := list.LastID
		// Bound the RAW cursor BEFORE trimming or encoding: the raw
		// value is what is encoded into after= and carried.
		if len(rawCursor) > maxCursorLen {
			runSec.markIncomplete()
			return nil, errPathNotOwned
		}
		cursor := strings.TrimSpace(rawCursor)
		if cursor == "" {
			return nil, decodeErr(next, prefixSec, "invalid upstream response")
		}
		if usedCursors[cursor] {
			return nil, decodeErr(next, prefixSec, "repeated pagination cursor")
		}
		usedCursors[cursor] = true
		if page == 19 {
			return nil, decodeErr(next, prefixSec, "pagination limit reached with more data pending")
		}
		parsed, errParse := url.Parse(target)
		if errParse != nil {
			return nil, decodeErr(next, prefixSec, "invalid upstream response")
		}
		query := parsed.Query()
		query.Set("after", cursor)
		parsed.RawQuery = query.Encode()
		next = parsed.String()
		genCursor = cursor
	}
	finalSorted := runSec.list()
	finalForms := numericForms(finalSorted)
	if finalRevalHook != nil {
		finalRevalHook()
	}
	if errCtx := ctx.Err(); errCtx != nil {
		return nil, errCtx
	}
	finalKept := out[:0]
	for i := range out {
		if errCtx := ctx.Err(); errCtx != nil {
			return nil, errCtx
		}
		scrubModelForms(&out[i], finalSorted, finalForms)
		if out[i].ID != "" {
			finalKept = append(finalKept, out[i])
		}
	}
	out = finalKept
	return out, nil
}
func urlSec(raw string) []string {
	out, _ := urlSecFlag(raw)
	return out
}
func urlSecFlag(raw string) ([]string, bool) {
	out, over, bad := urlSecFlagEx(raw, "")
	return out, over || bad
}
func urlSecFlagEx(raw, skipAfterValue string) ([]string, bool, bool) {
	parsed, err := url.Parse(raw)
	if err != nil {
		// Unparseable credential-bearing
		return nil, false, true
	}
	// url.Parse does not validate
	badQuery := false
	if parsed.RawQuery != "" {
		if _, errQ := url.ParseQuery(parsed.RawQuery); errQ != nil {
			badQuery = true
		}
	}
	var out []string
	seen := map[string]bool{}
	over := false
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		if len(out) >= 256 {
			over = true
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	addUser := func(v string) {
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	if parsed.Host != "" {
		add(parsed.Host)
	}
	if hostname := parsed.Hostname(); hostname != "" && hostname != parsed.Host {
		add(hostname)
	}
	if port := parsed.Port(); port != "" {
		add(port)
	}
	eachBearingSeg(parsed.Path, func(seg, decoded string) {
		add(seg)
		add("/" + seg)
		add(decoded)
		add("/" + decoded)
		if esc := url.PathEscape(decoded); esc != "" && esc != seg {
			add(esc)
			add("/" + esc)
		}
	})
	if ep := parsed.EscapedPath(); ep != parsed.Path {
		eachBearingSeg(ep, func(seg, decoded string) {
			add(seg)
			add("/" + seg)
			add(decoded)
			add("/" + decoded)
		})
	}
	qv := parsed.Query()
	exemptAfter := false
	if skipAfterValue != "" {
		count := 0
		match := false
		for k, vals := range qv {
			if !strings.EqualFold(k, "after") {
				continue
			}
			for _, v := range vals {
				count++
				if v == skipAfterValue {
					match = true
				}
			}
		}
		exemptAfter = count == 1 && match
	}
	keys := make([]string, 0, len(qv))
	for k := range qv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		// An exempt plugin-generated cursor contributes NOTHING:
		// neither its key nor its value enter the secret set.
		if exemptAfter && strings.EqualFold(key, "after") {
			continue
		}
		add(key)
		if decKey := decodedTerminal(key, true); decKey != key {
			add(decKey)
		}
		for _, value := range qv[key] {
			add(value)
			for _, sf := range structuredForms(value) {
				add(sf)
			}
			if decVal := decodedTerminal(value, true); decVal != value {
				for _, sf := range structuredForms(decVal) {
					add(sf)
				}
			}
		}
	}
	for _, pair := range strings.Split(parsed.RawQuery, "&") {
		if pair == "" {
			continue
		}
		keyPart, _, _ := strings.Cut(pair, "=")
		if exemptAfter && strings.EqualFold(decodedTerminal(keyPart, true), "after") {
			continue
		}
		add(keyPart)
		if decKey := decodedTerminal(keyPart, true); decKey != keyPart {
			add(decKey)
		}
		add(pair)
		if decoded, errU := url.QueryUnescape(pair); errU == nil && decoded != pair {
			add(decoded)
		}
		comp := pair
		if _, v, ok := strings.Cut(pair, "="); ok {
			comp = v
		}
		if comp == "" {
			continue
		}
		add(comp)
		if decoded, errU := url.QueryUnescape(comp); errU == nil && decoded != comp {
			add(decoded)
			for _, sf := range structuredForms(decoded) {
				add(sf)
			}
		}
		for _, sf := range structuredForms(comp) {
			add(sf)
		}
	}
	// Fragment is credential-bearing
	if parsed.Fragment != "" {
		add(parsed.Fragment)
		if dec := decodedFragmentForm(parsed.Fragment); dec != parsed.Fragment {
			add(dec)
		}
		for _, sf := range structuredForms(parsed.Fragment) {
			add(sf)
		}
		rest := parsed.EscapedFragment()
		if rest == "" {
			rest = parsed.Fragment
		}
		for rest != "" {
			part, tail, _ := strings.Cut(rest, "&")
			add(part)
			if dec := decodedFragmentForm(part); dec != part {
				add(dec)
			}
			if _, val, hasEq := strings.Cut(part, "="); hasEq && val != "" {
				add(val)
				if dec := decodedFragmentForm(val); dec != val {
					add(dec)
				}
			}
			rest = tail
		}
	}
	if esc := parsed.EscapedFragment(); esc != "" && esc != parsed.Fragment {
		add(esc)
		if dec := decodedFragmentForm(esc); dec != esc {
			add(dec)
		}
	}
	if parsed.RawFragment != "" && parsed.RawFragment != parsed.Fragment {
		add(parsed.RawFragment)
		if dec := decodedFragmentForm(parsed.RawFragment); dec != parsed.RawFragment {
			add(dec)
		}
	}
	if parsed.User != nil {
		username := parsed.User.Username()
		if username != "" {
			addUser(username)
		}
		rawUser, _, _ := strings.Cut(parsed.User.String(), ":")
		if rawUser != "" && rawUser != username {
			addUser(rawUser)
		}
		if password, ok := parsed.User.Password(); ok && password != "" {
			addUser(password)
		}
		if _, rawPassword, hasColon := strings.Cut(parsed.User.String(), ":"); hasColon && rawPassword != "" {
			addUser(rawPassword)
		}
		if encoded := parsed.User.String(); encoded != "" {
			addUser(encoded)
		}
		password, hasPassword := parsed.User.Password()
		if !hasPassword {
			password = ""
		}
		addUser(base64.StdEncoding.EncodeToString([]byte(username + ":" + password)))
	}
	return out, over, badQuery
}
func addURLSec(s *sensSet, raw string) {
	if s == nil {
		return
	}
	addURLSecEx(s, raw, "")
}
func addURLSecEx(s *sensSet, raw, skipAfterValue string) {
	if s == nil {
		return
	}
	forms, over, bad := urlSecFlagEx(raw, skipAfterValue)
	if bad {
		s.markIncomplete()
	}
	if over {
		s.markURLOver()
	}
	s.add(forms...)
}

var errTooManyRedirects = errors.New("stopped after 10 redirects")

func cloneHop(caller *http.Client, hopSec *sensSet) *http.Client {
	return cloneHopGen(context.Background(), caller, hopSec, "", nil)
}

type locGuardTransport struct {
	base   http.RoundTripper
	sec    *sensSet
	cursor string
}

func (g *locGuardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := g.base.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		locs := resp.Header.Values("Location")
		distinct := map[string]bool{}
		for _, l := range locs {
			distinct[l] = true
		}
		if len(distinct) > 1 {
			if g.sec != nil {
				g.sec.markIncomplete()
			}
			_ = resp.Body.Close()
			return nil, errIncompleteHarvest
		}
		if loc := resp.Header.Get("Location"); loc != "" {
			// Size limit BEFORE parsing or harvesting.
			if len(loc) > maxAttribCandidate {
				if g.sec != nil {
					g.sec.markIncomplete()
				}
				_ = resp.Body.Close()
				return nil, errPathNotOwned
			}
			parsedLoc, errP := url.Parse(loc)
			if errP != nil || parsedLoc.Opaque != "" {
				if g.sec != nil {
					g.sec.markIncomplete()
				}
				_ = resp.Body.Close()
				return nil, errIncompleteHarvest
			}
			// masked with these forms
			if g.sec != nil {
				addURLSecEx(g.sec, loc, g.cursor)
				for _, f := range pathTerminalForms(loc) {
					g.sec.add(f)
				}
				if g.sec.overflowed() {
					_ = resp.Body.Close()
					return nil, errSensOverflow
				}
			}
		}
	}
	return resp, nil
}

func cloneHopGen(ctx context.Context, caller *http.Client, hopSec *sensSet, genCursor string, policy func(string) bool, base ...*sensSet) *http.Client {
	if caller == nil {
		caller = &http.Client{}
	}
	cloned := *caller
	baseTransport := cloned.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	cloned.Transport = &locGuardTransport{base: baseTransport, sec: hopSec, cursor: genCursor}
	original := caller.CheckRedirect
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req != nil && req.URL != nil {
			if len(req.URL.String()) > maxAttribCandidate {
				// Refused BEFORE harvesting.
				hopSec.markIncomplete()
				return errPathNotOwned
			}
			addURLSecEx(hopSec, req.URL.String(), genCursor)
			for _, f := range pathTerminalForms(req.URL.String()) {
				hopSec.add(f)
			}
			if _, errQ := url.ParseQuery(req.URL.RawQuery); errQ != nil {
				hopSec.markIncomplete()
				return errors.New("redirect with malformed query")
			}
			// Ownership enforced BEFORE the redirect hop is sent.
			if policy != nil && !policy(req.URL.String()) {
				return errPathNotOwned
			}
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if len(via) > 0 {
			if prev := via[len(via)-1]; prev != nil && prev.URL != nil {
				addURLSecEx(hopSec, prev.URL.String(), genCursor)
				for _, f := range pathTerminalForms(prev.URL.String()) {
					hopSec.add(f)
				}
			}
		}
		if hopSec.overflowed() {
			return errSensOverflow
		}
		if len(base) > 0 && base[0] != nil {
			if base[0].overflowed() {
				return errSensOverflow
			}
			probe := newSens()
			probe.addAll(base[0])
			probe.addAll(hopSec)
			if probe.overflowed() {
				return errSensOverflow
			}
		}
		if original != nil {
			return original(req, via)
		}
		if len(via) >= 10 {
			return errTooManyRedirects
		}
		return nil
	}
	return &cloned
}
func transErrCat(err error) string {
	switch {
	case errors.Is(err, errTooManyRedirects):
		return "too many redirects"
	case errors.Is(err, context.Canceled):
		return "request cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "request timed out"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "upstream request timed out"
	}
	return "upstream request failed"
}
func readErrCat(err error) string {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "reading upstream response timed out"
	}
	return "reading upstream response failed"
}

func pathCredKnown(p string, known []string) bool {
	if pathCred(p) {
		return true
	}
	if p == "" {
		return false
	}
	knownSet := map[string]bool{}
	for _, k := range known {
		if k == "" {
			continue
		}
		knownSet[k] = true
		if dec := decodedTerminal(k); dec != "" {
			knownSet[dec] = true
		}
	}
	if len(knownSet) == 0 {
		return false
	}
	clean := strings.TrimSuffix(p, "/")
	// Complete-path credential
	if knownSet[p] || knownSet[clean] || knownSet[decodedTerminal(p)] || knownSet[decodedTerminal(clean)] {
		return true
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" {
			continue
		}
		if knownSet[seg] || knownSet[decodedTerminal(seg)] {
			return true
		}
	}
	return false
}
func pathCred(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	if strings.ContainsAny(p, "?#") {
		return true
	}
	if strings.Contains(p, "://") || strings.Contains(p, "@") {
		return true
	}
	if !strings.Contains(p, "/") {
		return true
	}
	return pathSegCred(p)
}

func lastNonemptyIdx(parts []string) int {
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			return i
		}
	}
	return -1
}
func pathSegCred(p string) bool {
	parts := strings.Split(p, "/")
	term := lastNonemptyIdx(parts)
	for i, seg := range parts {
		if segCleanAt(seg, i == term) {
			continue
		}
		return true
	}
	return false
}

func segClean(seg string) bool { return segCleanAt(seg, false) }
func segCleanAt(seg string, terminal bool) bool {
	if seg == "" {
		return true
	}
	dec := decodedTerminal(seg)
	if knownCatalog[strings.ToLower(seg)] || knownCatalog[strings.ToLower(dec)] {
		return true
	}
	decV := dec
	if len(decV) > 1 && (decV[0] == 'v' || decV[0] == 'V') {
		rest := decV[1:]
		allDigit := rest != ""
		for _, r := range rest {
			if r < '0' || r > '9' {
				allDigit = false
				break
			}
		}
		if allDigit {
			return true
		}
		return false
	}
	if dec == "" {
		return false
	}
	for _, r := range dec {
		if r < '0' || r > '9' {
			return false
		}
	}
	return !terminal
}
func authorityShape(p string) string {
	decFull := decodedTerminal(p)
	if strings.Contains(p, "://") || strings.Contains(decFull, "://") ||
		strings.Contains(strings.ToLower(p), "%3a%2f%2f") {
		return p
	}
	for _, seg := range strings.Split(p, "/") {
		for _, cand := range []string{seg, decodedTerminal(seg)} {
			if i := strings.LastIndex(cand, "@"); i > 0 && strings.Contains(cand[:i], ":") {
				return seg
			}
		}
		if strings.Contains(seg, "://") {
			return seg
		}
	}
	return ""
}
func eachBearingSeg(ep string, fn func(seg, decoded string)) {
	parts := strings.Split(ep, "/")
	term := lastNonemptyIdx(parts)
	for idx, seg := range parts {
		if segCleanAt(seg, idx == term) {
			continue
		}
		fn(seg, decodedTerminal(seg))
		for _, sep := range []string{"%2F", "%2f", "%23"} {
			for _, piece := range strings.Split(seg, sep) {
				fn(piece, decodedTerminal(piece))
			}
		}
		if i := strings.LastIndex(decodedTerminal(seg), "@"); i > 0 {
			userinfo := decodedTerminal(seg)[:i]
			fn(userinfo, userinfo)
			if j := strings.Index(userinfo, ":"); j >= 0 {
				fn(userinfo[:j], userinfo[:j])
				fn(userinfo[j+1:], userinfo[j+1:])
			}
		}
	}
}
func redactPath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if !strings.Contains(p, "/") {
		return "***"
	}
	trimmed := strings.TrimRight(p, "/")
	// Mask every bearing segment
	parts := strings.Split(trimmed, "/")
	changed := false
	for i, seg := range parts {
		if !segCleanAt(seg, i == len(parts)-1) {
			parts[i] = "***"
			changed = true
		}
	}
	if !changed {
		return p
	}
	return strings.Join(parts, "/")
}
func decodedTerminal(terminal string, query ...bool) string {
	unesc := url.PathUnescape
	if len(query) > 0 && query[0] {
		unesc = url.QueryUnescape
	}
	if dec, errU := unesc(terminal); errU == nil {
		return dec
	}
	return terminal
}

func decodedFragmentForm(terminal string) string {
	if dec, errU := url.PathUnescape(terminal); errU == nil {
		return dec
	}
	return terminal
}
func pathTerminalForms(rawURL string) []string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil
	}
	ep := parsed.EscapedPath()
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	eachBearingSeg(ep, func(seg, decoded string) {
		add(seg)
		add("/" + seg)
		add(decoded)
		add("/" + decoded)
		if esc := url.PathEscape(decoded); esc != "" && esc != seg {
			add(esc)
			add("/" + esc)
		}
	})
	return out
}

// yamlIntForm mirrors yamlIntValue for a bare scalar string.
func yamlIntForm(s string) (int64, bool) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(s), &node); err != nil {
		return 0, false
	}
	if len(node.Content) == 0 {
		return 0, false
	}
	return yamlIntValue(node.Content[0])
}

func numericForms(secrets []string) map[string]bool {
	forms := make(map[string]bool, len(secrets)*2)
	for _, s := range secrets {
		if s == "" {
			continue
		}
		forms[s] = true
		if dec, errU := url.QueryUnescape(s); errU == nil {
			forms[dec] = true
		}
		// Exact-decimal normalization: a credential spelled as a
		// numeric token (1e6, 1_000_000) must match its decimal
		// rendering after jsonInt conversion.
		for _, cand := range []string{s, decodedTerminal(s)} {
			if v, ok := exactDecimalInt(cand); ok {
				forms[strconv.FormatInt(v, 10)] = true
			}
			// YAML integer spellings (0x, 0o, leading-0, sexagesimal
			// via yaml decode) mirror yamlIntValue semantics.
			if v, ok := yamlIntForm(cand); ok {
				forms[strconv.FormatInt(v, 10)] = true
			}
		}
	}
	return forms
}
func scrubModel(model *upModel, secrets []string) {
	scrubModelForms(model, secrets, nil)
}
func scrubModelForms(model *upModel, secrets []string, precomputed map[string]bool) {
	if model == nil {
		return
	}
	// Identifiers are never
	if containsAnySecret(model.ID, secrets) {
		model.ID = ""
	}
	if containsAnySecret(model.OwnedBy, secrets) {
		model.OwnedBy = ""
	}
	model.DisplayName = scrubScalar(model.DisplayName, secrets)
	model.Input = scrubList(model.Input, secrets)
	model.Output = scrubList(model.Output, secrets)
	if model.ContextLength > 0 {
		forms := precomputed
		if forms == nil {
			forms = numericForms(secrets)
		}
		if forms[strconv.FormatInt(model.ContextLength, 10)] {
			model.ContextLength = 0
		}
	}
}

// decodedSpellings returns the value plus its bounded partial
// percent-decoding: every VALID %XX escape is decoded, malformed
// escapes stay literal, so one bad escape elsewhere never disables
// detection of a valid encoded credential.
func decodedSpellings(value string) []string {
	out := []string{value}
	var buf []byte
	changed := false
	for i := 0; i < len(value); i++ {
		if i+2 < len(value) && value[i] == '%' {
			hi, okH := unhex(value[i+1])
			lo, okL := unhex(value[i+2])
			if okH && okL {
				buf = append(buf, byte(hi<<4|lo))
				changed = true
				i += 2
				continue
			}
		}
		buf = append(buf, value[i])
	}
	if changed {
		out = append(out, string(buf))
	}
	// Also the whole-value decodes when they succeed.
	if dec, err := url.PathUnescape(value); err == nil && dec != value && !slices.Contains(out, dec) {
		out = append(out, dec)
	}
	if dec, err := url.QueryUnescape(value); err == nil && dec != value && !slices.Contains(out, dec) {
		out = append(out, dec)
	}
	return out
}

const maxAttribCandidate = 262144
const maxCursorLen = 8192

var chargeProbe func(units int)
var scanProbe func()

func unhex(c byte) (int, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0'), true
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10, true
	}
	return 0, false
}

// containsCredSpelling matches a credential literally or through
// bounded partial percent-decoding: any reversible URL-escaped
// spelling of the credential counts as the credential itself.
func containsCredSpelling(value, secret string) bool {
	if secret == "" || value == "" {
		return false
	}
	return credFormHit(decodedSpellings(value), secret)
}

func credFormHit(spellings []string, secret string) bool {
	for _, sp := range spellings {
		if strings.Contains(sp, secret) {
			return true
		}
	}
	return false
}

func containsAnySecret(value string, secrets []string) bool {
	if value == "" {
		return false
	}
	spellings := decodedSpellings(value)
	for _, s := range secrets {
		if credFormHit(spellings, s) {
			return true
		}
	}
	return false
}
func scrubScalar(value string, secrets []string) string {
	if value == "" {
		return value
	}
	spellings := decodedSpellings(value)
	for _, secret := range secrets {
		// Raw and reversible URL-escaped spellings both count.
		if credFormHit(spellings, secret) {
			return ""
		}
	}
	return value
}
func scrubList(values []string, secrets []string) []string {
	if len(values) == 0 {
		return values
	}
	for _, value := range values {
		if scrubScalar(value, secrets) == "" && strings.TrimSpace(value) != "" {
			return nil
		}
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		v := strings.TrimSpace(value)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
func sensitiveForms(p string) []string {
	token := strings.TrimSpace(p)
	if !pathCred(token) || strings.ContainsAny(token, "/?#") {
		return nil
	}
	out := []string{token, "/" + token}
	if escaped := url.PathEscape(token); escaped != "" && escaped != token {
		out = append(out, escaped, "/"+escaped)
	}
	if decoded, errU := url.PathUnescape(token); errU == nil && decoded != token {
		out = append(out, decoded, "/"+decoded)
	}
	return out
}

var knownCatalog = map[string]bool{"models": true, "catalog": true, "model": true, "custom": true}

func redactU(raw string) string {
	return redactUWithSecrets(raw, nil)
}

// redactUWithSecrets renders
func redactUWithSecrets(raw string, secrets []string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" {
		return "***"
	}
	parsed.User = nil
	parsed.Host = "***"
	known := map[string]bool{}
	for _, s := range secrets {
		if s != "" {
			known[s] = true
			if dec := decodedTerminal(s); dec != "" {
				known[dec] = true
			}
			if dec := decodedTerminal(s, true); dec != "" {
				known[dec] = true
			}
		}
	}
	var residual []string
	if ep := parsed.EscapedPath(); ep != "" {
		eachBearingSeg(ep, func(seg, decoded string) {
			residual = append(residual, seg, decoded)
		})
		trimmed := strings.TrimRight(ep, "/")
		parts := strings.Split(trimmed, "/")
		changed := false
		for i, seg := range parts {
			if seg == "" {
				continue
			}
			if !segCleanAt(seg, i == len(parts)-1) || known[seg] || known[decodedTerminal(seg)] || known[decodedTerminal(seg, true)] {
				parts[i] = "***"
				changed = true
			}
		}
		if changed {
			joined := strings.Join(parts, "/")
			parsed.Path = decodedTerminal(joined)
			parsed.RawPath = joined
		}
	}
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	out := parsed.String()
	seen := map[string]bool{}
	for _, form := range residual {
		if form != "" && form != "***" && !seen[form] {
			seen[form] = true
			out = strings.ReplaceAll(out, form, "***")
		}
	}
	return out
}
func redactUSec(raw string, secrets ...string) string {
	out := redactUWithSecrets(raw, secrets)
	seen := map[string]bool{}
	add := func(form string) {
		if form == "" || seen[form] {
			return
		}
		seen[form] = true
		out = strings.ReplaceAll(out, form, "***")
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		add(secret)
		add("/" + secret)
		if escaped := url.PathEscape(secret); escaped != secret {
			add(escaped)
			add("/" + escaped)
		}
		if decoded, errU := url.PathUnescape(secret); errU == nil && decoded != secret {
			add(decoded)
			add("/" + decoded)
		}
	}
	return out
}
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

const snipSuppressed = "[upstream response suppressed]"

func jsonLikeHead(b []byte) bool {
	s := string(b)
	for {
		t := strings.TrimSpace(s)
		t = strings.TrimPrefix(t, "\xef\xbb\xbf")
		if t == s {
			s = t
			break
		}
		s = t
	}
	for _, p := range []string{"{", "[", "\""} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
func redactSnip(ctx context.Context, b []byte, secrets ...string) string {
	if ctx != nil && ctx.Err() != nil {
		return snipSuppressed
	}
	// Oversized upstream bodies are suppressed whole: no clipped
	// prefix is emitted, so no credential fragment can survive a
	// split at the boundary in any encoding.
	if len(b) > 65536 {
		return snipSuppressed
	}
	head := b
	trimmed := strings.TrimSpace(string(head))
	sorted := append([]string(nil), secrets...)
	slices.SortStableFunc(sorted, func(a, b string) int {
		return len(b) - len(a)
	})
	scrub := func(s string) string {
		for _, secret := range sorted {
			if secret == "" {
				continue
			}
			if ctx != nil && ctx.Err() != nil {
				return snipSuppressed
			}
			s = strings.ReplaceAll(s, secret, "***")
			if esc := jsonEscapeForm(secret); esc != secret {
				s = strings.ReplaceAll(s, esc, "***")
			}
		}
		return s
	}
	s := trimmed
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var decoded any
	wholeOK := false
	if jsonErr := dec.Decode(&decoded); jsonErr == nil && decoded != nil {
		var extra any
		if errSecond := dec.Decode(&extra); errors.Is(errSecond, io.EOF) {
			wholeOK = true
		}
	}
	if wholeOK {
		scrubbed := scrubJSONValueForms(ctx, decoded, sorted, numericForms(sorted))
		if scrubbedStr, okStr := scrubbed.(string); okStr && scrubbedStr == snipSuppressed {
			return snipSuppressed
		}
		if reenc, errEnc := json.Marshal(scrubbed); errEnc == nil {
			s = string(reenc)
		}
		s = scrub(s)
	} else if jsonLikeHead(head) {
		return snipSuppressed
	} else {
		s = scrub(s)
	}
	if s == snipSuppressed {
		return snipSuppressed
	}
	if ctx != nil && ctx.Err() != nil {
		return snipSuppressed
	}
	for _, secret := range sorted {
		if secret != "" && credFormHit(decodedSpellings(s), secret) {
			return snipSuppressed
		}
	}
	s = tokenPattern.ReplaceAllString(s, "***")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
func scrubJSONValue(ctx context.Context, v any, sorted []string) any {
	return scrubJSONValueForms(ctx, v, sorted, nil)
}

// scrubJSONValueForms scrubs with precomputed numeric forms
// (computed once per snapshot by redactSnip callers).
func scrubJSONValueForms(ctx context.Context, v any, sorted []string, numForms map[string]bool) any {
	if ctx != nil && ctx.Err() != nil {
		return snipSuppressed
	}
	switch t := v.(type) {
	case string:
		out := t
		for _, secret := range sorted {
			if ctx != nil && ctx.Err() != nil {
				return snipSuppressed
			}
			if secret != "" && strings.Contains(out, secret) {
				out = strings.ReplaceAll(out, secret, "***")
			}
		}
		return out
	case []any:
		for i := range t {
			t[i] = scrubJSONValueForms(ctx, t[i], sorted, numForms)
			if sStr, okStr := t[i].(string); okStr && sStr == snipSuppressed {
				return snipSuppressed
			}
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = scrubJSONValueForms(ctx, t[k], sorted, numForms)
			if sStr, okStr := t[k].(string); okStr && sStr == snipSuppressed {
				return snipSuppressed
			}
		}
		return t
	case json.Number:
		// Exact numeric token: literal reflection OR normalized
		// decimal equivalence with a credential form.
		out := t.String()
		for _, secret := range sorted {
			if secret != "" && strings.Contains(out, secret) {
				out = strings.ReplaceAll(out, secret, "***")
			}
		}
		if out != t.String() {
			return out
		}
		if numForms == nil {
			numForms = numericForms(sorted)
		}
		for _, cand := range []string{out, decodedTerminal(out)} {
			if v, ok := exactDecimalInt(cand); ok && numForms[strconv.FormatInt(v, 10)] {
				return "***"
			}
			if v, ok := yamlIntForm(cand); ok && numForms[strconv.FormatInt(v, 10)] {
				return "***"
			}
		}
		return t
	default:
		return v
	}
}
func jsonEscapeForm(secret string) string {
	raw, err := json.Marshal(secret)
	if err != nil || len(raw) < 2 {
		return secret
	}
	return string(raw[1 : len(raw)-1])
}

var tokenPattern = regexp.MustCompile(`\b(?:sk-|rk-|key-|Bearer )?[A-Za-z0-9_\-]{24,}\b`)

func docRoot(doc *yaml.Node) *yaml.Node {
	if doc == nil {
		return nil
	}
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		return doc.Content[0]
	}
	return doc
}
func derefNode(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}
func mapLk(m *yaml.Node, key string) *yaml.Node {
	node, _ := mapLkState(m, key)
	return node
}
func mapLkState(m *yaml.Node, key string) (node *yaml.Node, unresolved bool) {
	return mapLkBound2(m, key, map[*yaml.Node]bool{}, 0)
}
func mapLkBound(m *yaml.Node, key string, seen map[*yaml.Node]bool, depth int) *yaml.Node {
	node, _ := mapLkBound2(m, key, seen, depth)
	return node
}
func isMergeKey(k *yaml.Node) bool {
	return k != nil && k.Kind == yaml.ScalarNode && k.Tag == "!!merge" && k.Value == "<<"
}

type mergeValidCtx struct {
	memo   map[mergeValidKey]bool
	budget int
}
type mergeValidKey struct {
	node  *yaml.Node
	depth int
}

func newMergeValidCtx() *mergeValidCtx {
	return &mergeValidCtx{memo: map[mergeValidKey]bool{}, budget: 8192}
}
func mergeSourceValid(n *yaml.Node, seen map[*yaml.Node]bool, depth int) bool {
	return mergeSourceValidCtx(n, seen, depth, newMergeValidCtx())
}
func mergeSourceValidCtx(n *yaml.Node, seen map[*yaml.Node]bool, depth int, ctx *mergeValidCtx) bool {
	if depth > 32 {
		return false
	}
	n = derefNode(n)
	if n == nil {
		return false
	}
	if seen[n] {
		return false
	}
	key := mergeValidKey{node: n, depth: depth}
	if okMemo, seenMemo := ctx.memo[key]; seenMemo {
		return okMemo
	}
	if ctx.budget <= 0 {
		return false
	}
	ctx.budget--
	seen[n] = true
	defer delete(seen, n)
	valid := mergeSourceValidInnerCtx(n, seen, depth, ctx)
	ctx.memo[key] = valid
	return valid
}
func mergeSourceValidInnerCtx(n *yaml.Node, seen map[*yaml.Node]bool, depth int, ctx *mergeValidCtx) bool {
	if n.Kind == yaml.SequenceNode {
		for _, item := range n.Content {
			deref := derefNode(item)
			if deref == nil || deref.Kind != yaml.MappingNode {
				return false
			}
			if !mergeSourceValidCtx(deref, seen, depth+1, ctx) {
				return false
			}
		}
		return len(n.Content) > 0
	}
	if n.Kind != yaml.MappingNode {
		return false
	}
	merges := 0
	var nested []*yaml.Node
	seenKeys := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if isMergeKey(k) {
			merges++
			nested = append(nested, v)
			continue
		}
		if k.Value == "<<" {
			return false
		}
		if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
			return false
		}
		if seenKeys[k.Value] {
			return false
		}
		seenKeys[k.Value] = true
	}
	if merges > 1 {
		return false
	}
	for _, child := range nested {
		if !mergeSourceValidCtx(child, seen, depth+1, ctx) {
			return false
		}
	}
	return true
}
func mapLkBound2(m *yaml.Node, key string, seen map[*yaml.Node]bool, depth int) (*yaml.Node, bool) {
	if depth > 32 {
		return nil, true
	}
	m = derefNode(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, false
	}
	if seen[m] {
		return nil, true
	}
	seen[m] = true
	var merged []*yaml.Node
	dupExplicit := false
	seenExplicit := false
	var explicitVal *yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if isMergeKey(k) {
			merged = append(merged, v)
			continue
		}
		if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
			return nil, true
		}
		if k.Value == "<<" {
			return nil, true
		}
		if k.Value == key && key != "<<" {
			if seenExplicit {
				dupExplicit = true
			}
			seenExplicit = true
			if explicitVal == nil {
				explicitVal = v
			}
		}
	}
	if dupExplicit {
		return nil, true
	}
	if len(merged) > 1 {
		return nil, true
	}
	for _, mv := range merged {
		if !mergeSourceValid(mv, map[*yaml.Node]bool{}, depth+1) {
			return nil, true
		}
	}
	if explicitVal != nil {
		return explicitVal, false
	}
	if key == "<<" {
		return nil, false
	}
	unresolved := false
	for _, mv := range merged {
		mv = derefNode(mv)
		if mv == nil {
			unresolved = true
			continue
		}
		if mv.Kind == yaml.SequenceNode {
			for _, item := range mv.Content {
				item = derefNode(item)
				if item == nil || item.Kind != yaml.MappingNode {
					unresolved = true
					continue
				}
				hit, un := mapLkBound2(item, key, seen, depth+1)
				if hit != nil {
					if unresolved {
						return nil, true
					}
					return hit, false
				}
				if un {
					unresolved = true
				}
			}
			continue
		}
		if mv.Kind != yaml.MappingNode {
			unresolved = true
			continue
		}
		hit, un := mapLkBound2(mv, key, seen, depth+1)
		if hit != nil {
			if unresolved {
				return nil, true
			}
			return hit, false
		}
		if un {
			unresolved = true
		}
	}
	return nil, unresolved
}
func hasUnsafeAlias(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return true
	}
	for _, c := range n.Content {
		if hasUnsafeAlias(c) {
			return true
		}
	}
	return false
}
func scalarV(n *yaml.Node) string {
	n = derefNode(n)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}
func scalarSeq(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	out := make([]string, 0, len(n.Content))
	for _, item := range n.Content {
		if item.Kind == yaml.ScalarNode {
			out = append(out, item.Value)
		}
	}
	return out
}
func newScalar(value, tag string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
}
func newStringSeq(values []string) *yaml.Node {
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, value := range values {
		seq.Content = append(seq.Content, newScalar(value, "!!str"))
	}
	return seq
}

var modelKeyOrder = []string{
	"alias",
	"display-name",
	"force-mapping",
	"image",
	"input-modalities",
	"is-compat",
	"max-context-length",
	"name",
	"output-modalities",
	"thinking",
	"use-max-completion-tokens",
}

func keyRank(key string) int {
	for i, item := range modelKeyOrder {
		if item == key {
			return i
		}
	}
	return len(modelKeyOrder)
}
func setMap(m *yaml.Node, key string, value *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = value
			return
		}
	}
	insertAt := len(m.Content)
	for i := 0; i+1 < len(m.Content); i += 2 {
		if keyRank(m.Content[i].Value) > keyRank(key) {
			insertAt = i
			break
		}
	}
	next := make([]*yaml.Node, 0, len(m.Content)+2)
	next = append(next, m.Content[:insertAt]...)
	next = append(next, newScalar(key, "!!str"), value)
	next = append(next, m.Content[insertAt:]...)
	m.Content = next
}

type provRef struct {
	index       int
	name        string
	node        *yaml.Node
	models      *yaml.Node
	unsafe      bool
	unaccounted bool
}
type cfgDoc struct {
	path   string
	raw    []byte
	mode   os.FileMode
	doc    *yaml.Node
	hash   string
	indent int
	id     string
}

// readRegularFile reads only
func readRegularFile(path string) ([]byte, error) {
	f, errOpen := openNoBlockRead(path)
	if errOpen != nil {
		return nil, errOpen
	}
	defer func() { _ = f.Close() }()
	info, errStat := f.Stat()
	if errStat != nil {
		return nil, errStat
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("path is not a regular file")
	}
	raw, errRead := io.ReadAll(f)
	if errRead != nil {
		return nil, errRead
	}
	return raw, nil
}

func loadDoc(path string) (*cfgDoc, error) {
	lst, errLst := os.Lstat(path)
	if errLst != nil {
		return nil, fmt.Errorf("stat config: %w", errLst)
	}
	if lst.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("config path is a symlink; refusing")
	}
	if !lst.Mode().IsRegular() {
		return nil, errors.New("config path is not a regular file")
	}
	// Bytes, mode, and strong identity captured from ONE handle.
	handle, errOpen := openNoBlockRead(path)
	if errOpen != nil {
		return nil, fmt.Errorf("read config: %w", errOpen)
	}
	info, errStat := handle.Stat()
	if errStat != nil || !info.Mode().IsRegular() {
		_ = handle.Close()
		return nil, errors.New("config path is not a regular file")
	}
	docID := fileIDHandle(handle)
	raw, errRead := io.ReadAll(handle)
	_ = handle.Close()
	if errRead != nil {
		return nil, fmt.Errorf("read config: %w", errRead)
	}
	doc, errDocs := decodeDoc(raw)
	if errDocs != nil {
		return nil, errDocs
	}
	sum := sha256.Sum256(raw)
	return &cfgDoc{
		path:   path,
		raw:    raw,
		mode:   info.Mode().Perm(),
		doc:    doc,
		hash:   hex.EncodeToString(sum[:]),
		indent: detectInd(raw),
		id:     docID,
	}, nil
}
func decodeDoc(raw []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	documents := make([]*yaml.Node, 0, 2)
	for {
		var node yaml.Node
		errD := decoder.Decode(&node)
		if errors.Is(errD, io.EOF) {
			break
		}
		if errD != nil {
			return nil, fmt.Errorf("parse config: %s", sanitizeYAMLError(errD))
		}
		copyNode := node
		documents = append(documents, &copyNode)
	}
	if len(documents) == 0 {
		return nil, errors.New("config file is empty")
	}
	if len(documents) > 1 {
		return nil, fmt.Errorf("config contains %d YAML documents; refusing multi-document rewrite", len(documents))
	}
	return documents[0], nil
}
func detectInd(raw []byte) int {
	for _, line := range bytes.Split(raw, []byte("\n")) {
		n := 0
		for _, c := range line {
			if c != ' ' {
				break
			}
			n++
		}
		if n > 0 && n < len(line) {
			return n
		}
	}
	return 4
}
func (c *cfgDoc) encode() ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(c.indent)
	if err := enc.Encode(c.doc); err != nil {
		return nil, fmt.Errorf("encode config: %w", err)
	}
	if errClose := enc.Close(); errClose != nil {
		return nil, fmt.Errorf("close encoder: %w", errClose)
	}
	return buf.Bytes(), nil
}
func (c *cfgDoc) providers() ([]provRef, error) {
	root := docRoot(c.doc)
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, errors.New("config root is not a mapping")
	}
	var list *yaml.Node
	apiKeys, unAK := mapLkState(root, "api-keys")
	if unAK {
		return nil, errors.New("config: api-keys lookup unresolved")
	}
	if apiKeys != nil {
		derefAK := derefNode(apiKeys)
		if derefAK == nil || derefAK.Kind != yaml.MappingNode {
			return nil, errors.New("config: api-keys is not a mapping")
		}
		node, un := mapLkState(derefAK, "openai-compatibility")
		if un {
			return nil, errors.New("config: openai-compatibility lookup unresolved")
		}
		list = node
	} else {
		node, un := mapLkState(root, "openai-compatibility")
		if un {
			return nil, errors.New("config: openai-compatibility lookup unresolved")
		}
		list = node
	}
	if list == nil || list.Kind != yaml.SequenceNode {
		return []provRef{}, nil
	}
	out := make([]provRef, 0, len(list.Content))
	for itemIndex, item := range list.Content {
		deref := derefNode(item)
		if deref == nil || deref.Kind != yaml.MappingNode {
			out = append(out, provRef{index: itemIndex, name: "", node: item, unsafe: true, unaccounted: true})
			continue
		}
		nameNode, nameUnresolved := mapLkState(deref, "name")
		name := ""
		// An identity is ACCOUNTED
		unsafe := nameUnresolved
		unaccounted := true
		if nameNode != nil {
			plain := derefNode(nameNode)
			if plain != nil && plain.Kind == yaml.ScalarNode && plain.Tag == "!!str" && strings.TrimSpace(plain.Value) != "" {
				name = plain.Value
				if nameNode.Kind != yaml.AliasNode {
					unaccounted = false
					unsafe = nameUnresolved
				} else {
					unsafe = true
					unaccounted = false
				}
			} else {
				unsafe = true
			}
		}
		out = append(out, provRef{index: itemIndex, name: name, node: item, models: mapLk(deref, "models"), unsafe: unsafe, unaccounted: unaccounted})
	}
	return out, nil
}

type provCred struct {
	apiKey   string
	proxyURL string
}

func effectiveKey(raw string) string {
	return strings.TrimSpace(raw)
}

func scalarPolicy(n *yaml.Node) (string, bool) {
	n = derefNode(n)
	if n == nil {
		return "", true
	}
	if n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return "", false
	}
	if n.Tag == "!!binary" {
		decoded, errDecode := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(n.Value), ""))
		if errDecode != nil || len(decoded) == 0 {
			return "", false
		}
		trimmed := strings.TrimSpace(string(decoded))
		if trimmed == "" {
			return "", false
		}
		return trimmed, true
	}
	if n.Tag != "!!str" && n.Tag != "!!int" && n.Tag != "!!float" && n.Tag != "!!bool" {
		return "", false
	}
	// Empty/whitespace-only values
	trimmed := strings.TrimSpace(n.Value)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

// maskName sanitizes a provider
func maskName(name string) string {
	if name == "" {
		return "(unnamed)"
	}
	if len(name) > 64 || containsCredShape(name) {
		return "***"
	}
	return name
}
func sanitizeFSError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, os.ErrNotExist) {
		return "config file not found"
	}
	if errors.Is(err, os.ErrPermission) {
		return "config file access denied"
	}
	return "config file access failed"
}

var (
	errWriteRestored          = errors.New("write failed; original restored")
	errWriteRestoreFailed     = errors.New("write failed; restore failed")
	errWriteUnproven          = errors.New("write ownership unproven; live config left untouched")
	errWriteBackup            = errors.New("write backup failed")
	errWriteStaging           = errors.New("write staging failed")
	errWriteDirSync           = errors.New("sync config directory failed")
	errWriteConflict          = errors.New("config changed while syncing; retry")
	errWriteReread            = errors.New("re-read config failed")
	errWriteUnprovenPost      = errors.New("write ownership unproven after possible truncation; restoration skipped — verify live contents against the retained backup")
	errWritePathChanged       = errors.New("write completed but pathname changed during write; verify live contents against the retained backup")
	errWriteRestoreUnverified = errors.New("restore wrote a detached file; live pathname unverified")
	errWriteBackupGone        = errors.New("published backup no longer provable")
	errWriteUnverifiedContent = errors.New("written content unverified on the live pathname; backup retained")
)

// (never free-text masked) so
func writeOutcomeCode(err error) string {
	switch {
	case errors.Is(err, errWriteRestoreFailed):
		return "restore_failed"
	case errors.Is(err, errWriteUnproven):
		return "unproven_preopen"
	case errors.Is(err, errWriteUnprovenPost):
		return "possible_truncation"
	case errors.Is(err, errWritePathChanged):
		return "path_changed_post_write"
	case errors.Is(err, errWriteRestoreUnverified):
		return "restore_unverified"
	case errors.Is(err, errWriteUnverifiedContent):
		return "unverified_write"
	case errors.Is(err, errWriteRestored):
		return "restored"
	case errors.Is(err, errWriteBackup):
		return "backup_failed"
	case errors.Is(err, errWriteStaging):
		return "staging_failed"
	case errors.Is(err, errWriteDirSync):
		return "dir_sync_failed"
	case errors.Is(err, errWriteConflict):
		return "conflict"
	case errors.Is(err, errWriteReread):
		return "reread_failed"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "canceled"
	default:
		return ""
	}
}
func typedWriteError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var outcome error
	switch {
	case errors.Is(err, errWriteRestoreFailed):
		outcome = errWriteRestoreFailed
	case errors.Is(err, errWriteUnproven):
		outcome = errWriteUnproven
	case errors.Is(err, errWriteUnprovenPost):
		outcome = errWriteUnprovenPost
	case errors.Is(err, errWritePathChanged):
		outcome = errWritePathChanged
	case errors.Is(err, errWriteRestoreUnverified):
		outcome = errWriteRestoreUnverified
	case errors.Is(err, errWriteUnverifiedContent):
		outcome = errWriteUnverifiedContent
	case errors.Is(err, errWriteRestored):
		outcome = errWriteRestored
	case errors.Is(err, errWriteBackup):
		outcome = errWriteBackup
	case errors.Is(err, errWriteStaging):
		outcome = errWriteStaging
	case errors.Is(err, errWriteDirSync):
		outcome = errWriteDirSync
	case errors.Is(err, errWriteConflict):
		outcome = errWriteConflict
	case errors.Is(err, errWriteReread):
		outcome = errWriteReread
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	default:
		outcome = errors.New("write failed")
	}
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return errors.Join(ctxErr, outcome)
		}
	}
	return outcome
}
func sanitizeWriteError(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, errWriteRestoreFailed):
		return "write failed; restore failed (backup retained)"
	case errors.Is(err, errWriteUnproven):
		return "write ownership unproven; live config left untouched"
	case errors.Is(err, errWriteUnprovenPost):
		return "write ownership unproven after possible truncation; restoration skipped — verify live contents against the retained backup"
	case errors.Is(err, errWritePathChanged):
		return "write completed but pathname changed during write; verify live contents against the retained backup"
	case errors.Is(err, errWriteRestoreUnverified):
		return "restore did not reach the live config file; verify live contents against the retained backup"
	case errors.Is(err, errWriteUnverifiedContent):
		return "written content could not be verified on the live config file; verify live contents against the retained backup"
	case errors.Is(err, errWriteRestored):
		return "write failed; original restored"
	case errors.Is(err, errWriteBackup):
		return "write backup failed"
	case errors.Is(err, errWriteStaging):
		return "write staging failed"
	case errors.Is(err, errWriteDirSync):
		return "sync config directory failed"
	case errors.Is(err, errWriteConflict):
		return "config changed while syncing; retry"
	case errors.Is(err, errWriteReread):
		return sanitizeFSError(err)
	}
	if errors.Is(err, context.Canceled) {
		return "context canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "context deadline exceeded"
	}
	// Classification is sentinel-only.
	return "write failed"
}

func cfgCredForms(cfg Config) []string {
	var out []string
	if cfg.APIKey != "" {
		out = append(out, cfg.APIKey)
	}
	for _, k := range cfg.APIKeys {
		out = append(out, k)
	}
	return out
}

func cfgPathForms(cfg Config) []string {
	var out []string
	for _, v := range cfg.ModelsPaths {
		out = append(out, v)
		out = append(out, addURLSecForms(v)...)
		out = append(out, pathTerminalForms(v)...)
		out = append(out, sensitiveForms(v)...)
	}
	if cfg.UpstreamModelsPath != "" {
		out = append(out, cfg.UpstreamModelsPath)
		out = append(out, addURLSecForms(cfg.UpstreamModelsPath)...)
		out = append(out, pathTerminalForms(cfg.UpstreamModelsPath)...)
		out = append(out, sensitiveForms(cfg.UpstreamModelsPath)...)
	}
	return out
}

func addURLSecForms(raw string) []string {
	forms, _ := urlSecFlag(raw)
	return forms
}

// maskViewName masks a
func maskViewName(name string, secrets []string) string {
	if name == "" {
		return "(unnamed)"
	}
	for _, s := range secrets {
		if s != "" && containsCredSpelling(name, s) {
			return "***"
		}
	}
	return maskName(name)
}
func containsCredShape(s string) bool {
	for _, marker := range []string{"://", "@", "sk-", "Bearer "} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// credSecrets returns every
func credSecrets(creds []provCred) []string {
	var out []string
	for _, c := range creds {
		if c.apiKey != "" {
			out = append(out, c.apiKey)
		}
		if c.proxyURL != "" {
			out = append(out, proxyForms(c.proxyURL)...)
		}
	}
	return out
}
func prodHeadersSeeds(p *yaml.Node) []string {
	var out []string
	node, _ := mapLkState(p, "headers")
	node = derefNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return out
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		v := derefNode(node.Content[i+1])
		if v != nil && v.Kind == yaml.ScalarNode && v.Tag != "!!null" {
			if trimmed := strings.TrimSpace(v.Value); trimmed != "" {
				out = append(out, trimmed)
				out = append(out, v.Value)
			}
		}
	}
	return out
}
func provCreds(p *yaml.Node) []provCred {
	creds, _ := provCredsState(p)
	return creds
}

func collectHeaderSubtree(n *yaml.Node) ([]string, bool) {
	var out []string
	seen := map[*yaml.Node]bool{}
	budget := 4096
	var walk func(node *yaml.Node, depth int) bool
	walk = func(node *yaml.Node, depth int) bool {
		if node == nil || depth > 32 || budget <= 0 {
			return false
		}
		if seen[node] {
			return true
		}
		seen[node] = true
		budget--
		if node.Alias != nil {
			return walk(node.Alias, depth+1)
		}
		switch node.Kind {
		case yaml.ScalarNode:
			if node.Value != "" {
				out = append(out, node.Value, strings.TrimSpace(node.Value))
			}
			return true
		case yaml.MappingNode, yaml.SequenceNode:
			okAll := true
			for _, c := range node.Content {
				if !walk(c, depth+1) {
					okAll = false
				}
			}
			return okAll
		}
		return false
	}
	root := derefNode(n)
	if root == nil || root.Kind != yaml.MappingNode {
		return out, false
	}
	return out, walk(root, 0)
}
func collectShadowedCreds(entry *yaml.Node, out *[]string, complete *bool) {
	seen := map[*yaml.Node]bool{}
	budget := 1024
	var walk func(n *yaml.Node, depth int)
	walk = func(n *yaml.Node, depth int) {
		if n == nil || depth > 16 || budget <= 0 {
			*complete = false
			return
		}
		if seen[n] {
			return
		}
		seen[n] = true
		budget--
		n = derefNode(n)
		if n == nil {
			*complete = false
			return
		}
		if n.Kind == yaml.ScalarNode {
			if s, ok := scalarPolicy(n); ok && s != "" {
				*out = append(*out, effectiveKey(s))
			} else {
				*complete = false
			}
			return
		}
		if n.Kind != yaml.MappingNode {
			// Unsupported credential-bearing
			*complete = false
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if isMergeKey(k) {
				vv := derefNode(v)
				if vv == nil {
					*complete = false
					continue
				}
				if vv.Kind == yaml.SequenceNode {
					for _, item := range vv.Content {
						walk(item, depth+1)
					}
				} else {
					walk(vv, depth+1)
				}
				continue
			}
			keyD := derefNode(k)
			if keyD == nil || keyD.Kind != yaml.ScalarNode || keyD.Tag != "!!str" {
				*complete = false
				continue
			}
			if keyD.Value == "api-key" || keyD.Value == "proxy-url" {
				s, ok := scalarPolicy(v)
				if !ok {
					*complete = false
					continue
				}
				if s != "" {
					if keyD.Value == "api-key" {
						*out = append(*out, effectiveKey(s))
					} else {
						forms, over := proxyFormsFlag(s)
						*out = append(*out, forms...)
						if over {
							*complete = false
						}
					}
				}
			}
		}
	}
	walk(entry, 0)
}
func collectProviderMergeCreds(p *yaml.Node, out *[]string, complete *bool) {
	seen := map[*yaml.Node]bool{}
	budget := 4096
	var walk func(n *yaml.Node, depth int)
	walk = func(n *yaml.Node, depth int) {
		if n == nil || depth > 16 || budget <= 0 {
			*complete = false
			return
		}
		if seen[n] {
			return
		}
		seen[n] = true
		budget--
		n = derefNode(n)
		if n == nil || n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if isMergeKey(k) {
				vv := derefNode(v)
				if vv == nil {
					*complete = false
					continue
				}
				if vv.Kind == yaml.SequenceNode {
					for _, item := range vv.Content {
						walk(item, depth+1)
					}
				} else {
					walk(vv, depth+1)
				}
				continue
			}
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				continue
			}
			switch k.Value {
			case "keys", "api-key-entries":
				vv := derefNode(v)
				if vv == nil {
					*complete = false
					continue
				}
				if vv.Kind == yaml.SequenceNode {
					for _, entry := range vv.Content {
						ed := derefNode(entry)
						if ed != nil && ed.Kind == yaml.ScalarNode {
							if s, ok := scalarPolicy(entry); ok && s != "" {
								*out = append(*out, effectiveKey(s))
							} else {
								*complete = false
							}
							continue
						}
						collectShadowedCreds(entry, out, complete)
					}
				} else {
					*complete = false
				}
			case "proxy-url":
				s, ok := scalarPolicy(v)
				if !ok {
					*complete = false
					continue
				}
				if s != "" {
					forms, over := proxyFormsFlag(s)
					*out = append(*out, forms...)
					if over {
						*complete = false
					}
				}
			case "headers":
				vals, okAll := collectHeaderSubtree(v)
				if !okAll {
					*complete = false
				}
				for _, hv := range vals {
					*out = append(*out, hdrForms(hv)...)
				}
			}
		}
	}
	walk(p, 0)
}
func harvestCredForms(p *yaml.Node) ([]string, bool) {
	if p == nil {
		return nil, true
	}
	var out []string
	complete := true
	directPairs := func(m *yaml.Node, key string) []*yaml.Node {
		var vals []*yaml.Node
		m = derefNode(m)
		if m == nil || m.Kind != yaml.MappingNode {
			return vals
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			k := m.Content[i]
			if k != nil && k.Kind == yaml.ScalarNode && k.Tag == "!!str" && k.Value == key {
				vals = append(vals, m.Content[i+1])
			}
		}
		return vals
	}
	collectProxy := func(v string) {
		if v == "" {
			return
		}
		forms, over := proxyFormsFlag(v)
		out = append(out, forms...)
		if over {
			complete = false
		}
	}
	var collectEntry func(node *yaml.Node)
	collectEntry = func(node *yaml.Node) {
		node = derefNode(node)
		if node == nil {
			complete = false
			return
		}
		switch node.Kind {
		case yaml.MappingNode:
			for _, field := range []string{"api-key", "proxy-url"} {
				kn, un := mapLkState(node, field)
				if un {
					complete = false
					continue
				}
				if kn == nil {
					continue
				}
				v, ok := scalarPolicy(kn)
				if !ok {
					complete = false
					continue
				}
				if v == "" {
					continue
				}
				if field == "api-key" {
					out = append(out, effectiveKey(v))
				} else {
					collectProxy(v)
				}
			}
			for _, kn := range directPairs(node, "api-key") {
				if v, ok := scalarPolicy(kn); ok && v != "" {
					out = append(out, effectiveKey(v))
				}
			}
			collectShadowedCreds(node, &out, &complete)
		case yaml.ScalarNode:
			v, ok := scalarPolicy(node)
			if !ok {
				complete = false
				return
			}
			if v != "" {
				out = append(out, effectiveKey(v))
			}
		default:
			complete = false
		}
	}
	collectCollection := func(node *yaml.Node) bool {
		node = derefNode(node)
		if node == nil || node.Kind != yaml.SequenceNode {
			complete = false
			return false
		}
		for _, entry := range node.Content {
			collectEntry(entry)
		}
		return true
	}
	foundCollection := false
	for _, key := range []string{"keys", "api-key-entries"} {
		for _, coll := range directPairs(p, key) {
			if collectCollection(coll) {
				foundCollection = true
			}
		}
	}
	foundResolvedCollection := false
	collectionUnresolved := false
	if subtreeHasMerge(p, 0) {
		for _, key := range []string{"keys", "api-key-entries"} {
			resolved, unresolved := mapLkState(p, key)
			if unresolved {
				complete = false
				collectionUnresolved = true
				continue
			}
			if resolved != nil && collectCollection(resolved) {
				foundResolvedCollection = true
			}
		}
	}
	for _, gn := range directPairs(p, "proxy-url") {
		v, ok := scalarPolicy(gn)
		if !ok {
			complete = false
			continue
		}
		if v != "" {
			collectProxy(v)
		}
	}
	if subtreeHasMerge(p, 0) {
		collectProviderMergeCreds(p, &out, &complete)
	}
	foundDirectHeaders := false
	for _, hn := range directPairs(p, "headers") {
		foundDirectHeaders = true
		vals, okAll := collectHeaderSubtree(hn)
		if !okAll {
			complete = false
		}
		for _, v := range vals {
			out = append(out, hdrForms(v)...)
		}
	}
	if !foundDirectHeaders || subtreeHasMerge(p, 0) {
		resolved, unresolved := mapLkState(p, "headers")
		if unresolved {
			complete = false
		} else if resolved != nil {
			vals, okAll := collectHeaderSubtree(resolved)
			if !okAll {
				complete = false
			}
			for _, v := range vals {
				out = append(out, hdrForms(v)...)
			}
		}
	}
	_ = foundCollection
	_ = foundResolvedCollection
	_ = collectionUnresolved
	return out, complete
}

type mergeScan struct {
	memo   map[*yaml.Node]bool
	budget int
}

func subtreeHasMerge(n *yaml.Node, depth int) bool {
	if n == nil {
		return false
	}
	scan := &mergeScan{memo: map[*yaml.Node]bool{}, budget: 8192}
	return scan.has(n, depth)
}
func (s *mergeScan) has(n *yaml.Node, depth int) bool {
	if n == nil || depth > 32 {
		return false
	}
	if s.budget <= 0 {
		return true
	}
	if res, okRes := s.memo[n]; okRes {
		return res
	}
	s.budget--
	res := false
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if isMergeKey(n.Content[i]) {
				res = true
				break
			}
		}
	}
	if !res {
		for _, c := range n.Content {
			if s.has(c, depth+1) {
				res = true
				break
			}
		}
	}
	if !res && n.Alias != nil {
		res = s.has(n.Alias, depth+1)
	}
	s.memo[n] = res
	return res
}
func provCredsState(p *yaml.Node) ([]provCred, bool) {
	if p == nil {
		return nil, false
	}
	groupNode, groupUn := mapLkState(p, "proxy-url")
	groupProxy, groupOK := scalarPolicy(groupNode)
	if !groupOK {
		groupUn = true
	}
	proxyFor := func(entry *yaml.Node) (string, bool) {
		entryNode, entryUn := mapLkState(entry, "proxy-url")
		if entryUn {
			return "", true
		}
		if entryNode == nil {
			return groupProxy, groupUn
		}
		entryProxy, ok := scalarPolicy(entryNode)
		if !ok {
			return "", true
		}
		if entryProxy == "" {
			return "", false
		}
		return entryProxy, groupUn
	}
	var out []provCred
	unresolved := groupUn
	keysNode, keysUn := mapLkState(p, "keys")
	if keysUn {
		unresolved = true
	}
	entriesNode, entriesUn := mapLkState(p, "api-key-entries")
	if entriesUn {
		unresolved = true
	}
	if keysNode != nil && entriesNode != nil {
		// Conflicting credential
		unresolved = true
	}
	if keysNode != nil {
		if keysNode.Kind != yaml.SequenceNode {
			unresolved = true
		} else {
			for _, entry := range keysNode.Content {
				if entry.Kind == yaml.MappingNode {
					keyNode, keyUn := mapLkState(entry, "api-key")
					if keyUn {
						unresolved = true
						continue
					}
					if keyNode == nil {
						unresolved = true
						continue
					}
					key, ok := scalarPolicy(keyNode)
					if !ok {
						unresolved = true
						continue
					}
					px, un := proxyFor(entry)
					if un {
						unresolved = true
					}
					if k := effectiveKey(key); k != "" {
						out = append(out, provCred{apiKey: k, proxyURL: px})
					}
					continue
				}
				if entry.Kind != yaml.ScalarNode {
					unresolved = true
					continue
				}
				declared, okDecl := scalarPolicy(entry)
				if !okDecl {
					unresolved = true
					continue
				}
				if k := effectiveKey(declared); k != "" {
					out = append(out, provCred{apiKey: k, proxyURL: groupProxy})
				}
			}
		}
	}
	if len(out) > 0 && !unresolved {
		return out, false
	}
	if len(out) > 0 {
		return out, true
	}
	entries := entriesNode
	if entries != nil && entries.Kind == yaml.SequenceNode {
		for _, entry := range entries.Content {
			if entry.Kind != yaml.MappingNode {
				// Malformed credential
				unresolved = true
				continue
			}
			keyNode, keyUn := mapLkState(entry, "api-key")
			if keyUn {
				unresolved = true
				continue
			}
			key, ok := scalarPolicy(keyNode)
			if !ok {
				unresolved = true
				continue
			}
			if keyNode == nil {
				unresolved = true
				continue
			}
			px, un := proxyFor(entry)
			if un {
				unresolved = true
			}
			if k := effectiveKey(key); k != "" {
				out = append(out, provCred{apiKey: k, proxyURL: px})
			}
		}
	} else if entries != nil {
		unresolved = true
	}
	return out, unresolved
}
func providerKeys(p *yaml.Node) []string {
	var out []string
	for _, cred := range provCreds(p) {
		out = append(out, cred.apiKey)
	}
	return out
}
func providerKey(p *yaml.Node) string {
	keys := providerKeys(p)
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}
func provHeaders(p *yaml.Node) (map[string]string, error) {
	node, unresolved := mapLkState(p, "headers")
	if unresolved {
		return nil, errors.New("provider headers policy unresolved")
	}
	if node == nil {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("provider headers must be a mapping")
	}
	out := map[string]string{}
	canon := map[string]string{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		nameNode, vNode := node.Content[i], node.Content[i+1]
		if isMergeKey(nameNode) || nameNode.Value == "<<" {
			return nil, errors.New("provider headers must not use yaml merges")
		}
		if nameNode.Kind != yaml.ScalarNode || vNode.Kind != yaml.ScalarNode {
			return nil, errors.New("provider headers must be plain scalars")
		}
		if nameNode.Tag != "!!str" || vNode.Tag != "!!str" {
			return nil, errors.New("provider headers must be string scalars")
		}
		name := strings.TrimSpace(nameNode.Value)
		value := vNode.Value
		if vNode.Alias != nil {
			return nil, errors.New("provider header values must not be yaml aliases")
		}
		if name == "" || strings.TrimSpace(value) == "" {
			return nil, errors.New("provider headers need non-empty names and values")
		}
		key := strings.ToLower(name)
		if _, dup := canon[key]; dup {
			// Any duplicate (exact or
			return nil, errors.New("provider headers contain duplicate header names")
		}
		canon[key] = name
		out[name] = value
	}
	return out, nil
}
func provProxyDecoded(p *yaml.Node) string {
	if v, ok := scalarPolicy(mapLk(p, "proxy-url")); ok {
		return v
	}
	return ""
}
func provProxy(p *yaml.Node) string {
	if creds := provCreds(p); len(creds) > 0 {
		return creds[0].proxyURL
	}
	return provProxyDecoded(p)
}

type FieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before,omitempty"`
	After  any    `json:"after,omitempty"`
}
type ModelChange struct {
	Name   string        `json:"name"`
	Alias  string        `json:"alias,omitempty"`
	Fields []FieldChange `json:"fields"`
}
type ProviderReport struct {
	Name        string        `json:"name"`
	Endpoint    string        `json:"models_path,omitempty"`
	Upstream    int           `json:"upstream_models"`
	Configured  int           `json:"configured_models"`
	Matched     int           `json:"matched"`
	Unmatched   []string      `json:"unmatched,omitempty"`
	BareEntries []string      `json:"bare_entries,omitempty"`
	Changed     int           `json:"changed_models"`
	FieldCount  int           `json:"changed_fields"`
	Changes     []ModelChange `json:"changes,omitempty"`
	Skipped     string        `json:"skipped,omitempty"`
	UpstreamErr string        `json:"upstream_error,omitempty"`
}
type RunReport struct {
	OK               bool             `json:"ok"`
	DryRun           bool             `json:"dry_run"`
	StartedAt        string           `json:"started_at"`
	DurationMS       int64            `json:"duration_ms"`
	ConfigPath       string           `json:"config_path"`
	ConfigHashBefore string           `json:"config_hash_before,omitempty"`
	ConfigHashAfter  string           `json:"config_hash_after,omitempty"`
	Mode             string           `json:"mode"`
	Fields           []string         `json:"fields"`
	Providers        []ProviderReport `json:"providers"`
	ChangedFields    int              `json:"changed_fields"`
	Written          bool             `json:"written"`
	WriteOutcome     string           `json:"write_outcome,omitempty"`
	Backup           string           `json:"backup,omitempty"`
	Mismatch         []string         `json:"unexp_changes,omitempty"`
	Warnings         []string         `json:"warnings,omitempty"`
	Error            string           `json:"error,omitempty"`
	Retries          int              `json:"retries,omitempty"`
}
type syncOpts struct {
	DryRun   bool
	Provider string
}

var globalMu sync.Mutex

// provOwnsCredentialPath
func provOwnsCredentialPath(cfg Config, name string, creds []provCred, candidate string, docCredSrc []string, docURLForms []string, ownExtra ...[]string) bool {
	return provOwnsCredentialPathCtx(context.Background(), cfg, name, creds, candidate, docCredSrc, docURLForms, ownExtra...)
}

func provOwnsCredentialPathCtx(ctx context.Context, cfg Config, name string, creds []provCred, candidate string, docCredSrc []string, docURLForms []string, ownExtra ...[]string) bool {
	if ctx != nil && ctx.Err() != nil {
		// A cancelled run dispatches nothing.
		return false
	}
	// Size limit BEFORE any parsing of the candidate.
	if len(candidate) > maxAttribCandidate {
		return false
	}
	if _, q, hasQ := strings.Cut(candidate, "?"); hasQ {
		if hashIdx := strings.Index(q, "#"); hashIdx >= 0 {
			q = q[:hashIdx]
		}
		if _, errQ := url.ParseQuery(q); errQ != nil {
			return false
		}
	}
	budget := 200000
	components, complete := credentialComponentsBudget(ctx, &budget, candidate, docCredSrc, docURLForms)
	if !complete {
		// Attribution exceeded its budget or the run was
		// cancelled: refuse dispatch (fail closed).
		return false
	}
	own := credSecrets(creds)
	if ovr := cfg.keyOverride(name); ovr != "" {
		own = append(own, ovr)
	}
	for _, extra := range ownExtra {
		own = append(own, extra...)
	}
	ownSet := map[string]bool{}
	for _, f := range own {
		ownSet[f] = true
		if dec := decodedTerminal(f); dec != "" {
			ownSet[dec] = true
		}
	}
	// Short credentials cannot be attributed safely by substring:
	// a FOREIGN one embedded anywhere (raw or percent-encoded) in
	// the path or query is unattributable, so dispatch is refused.
	// Own short keys stay legitimate. This pass shares the same
	// ctx-aware budget as attribution above.
	candSpellings := decodedSpellings(candidate)
	if dec := decodedTerminal(candidate, true); dec != "" && !slices.Contains(candSpellings, dec) {
		candSpellings = append(candSpellings, dec)
	}
	for _, group := range append([][]string{docCredSrc, docURLForms}, ownExtra...) {
		for _, k := range group {
			if k == "" || len(k) >= 3 || ownSet[k] {
				continue
			}
			forms := []string{k}
			if dec := decodedTerminal(k); dec != "" && dec != k {
				forms = append(forms, dec)
			}
			for _, sp := range candSpellings {
				for _, form := range forms {
					budget -= len(sp) + len(form)
					if budget <= 0 || (ctx != nil && ctx.Err() != nil) {
						return false
					}
					if sp != form && strings.Contains(sp, form) {
						return false
					}
				}
			}
		}
	}
	if len(components) == 0 {
		return true
	}
	for _, comp := range components {
		if !ownSet[comp] {
			return false
		}
	}
	return true
}

func catalogWord(dec string) bool {
	if dec == "" {
		return false
	}
	if knownCatalog[strings.ToLower(dec)] {
		return true
	}
	if len(dec) > 1 && (dec[0] == 'v' || dec[0] == 'V') {
		rest := dec[1:]
		allDigit := rest != ""
		for _, r := range rest {
			if r < '0' || r > '9' {
				allDigit = false
				break
			}
		}
		if allDigit {
			return true
		}
	}
	return false
}

// credentialComponents is the ctx-free wrapper; callers holding a
// cancellable run pass credentialComponentsCtx.
func credentialComponents(p string, credSrc []string, urlForms ...[]string) []string {
	return credentialComponentsCtx(context.Background(), p, credSrc, urlForms...)
}

func credentialComponentsCtx(ctx context.Context, p string, credSrc []string, urlForms ...[]string) []string {
	comps, _ := credentialComponentsFull(ctx, p, credSrc, urlForms...)
	return comps
}

// credentialComponentsFull reports whether attribution completed
// within the shared work budget and the run context. On exhaustion
// or cancellation it returns incomplete=false (fail-closed).
func credentialComponentsFull(ctx context.Context, p string, credSrc []string, urlForms ...[]string) ([]string, bool) {
	budget := 200000
	return credentialComponentsBudget(ctx, &budget, p, credSrc, urlForms...)
}

func credentialComponentsBudget(ctx context.Context, budget *int, p string, credSrc []string, urlForms ...[]string) ([]string, bool) {
	if p == "" {
		return nil, true
	}
	// Size cap BEFORE parsing/decoding: an upstream-derived
	// candidate larger than this is refused, not processed.
	if len(p) > maxAttribCandidate {
		return nil, false
	}
	// charge records work against the SHARED budget and reports
	// exhaustion; cancellation is observed at the same points.
	charge := func(n int) bool {
		if chargeProbe != nil {
			chargeProbe(n)
		}
		*budget -= n
		if *budget <= 0 {
			return false
		}
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		return true
	}
	srcSet := map[string]bool{}
	for _, k := range credSrc {
		if k == "" {
			continue
		}
		srcSet[k] = true
		if dec := decodedTerminal(k); dec != "" {
			srcSet[dec] = true
		}
	}
	urlSet := map[string]bool{}
	for _, group := range urlForms {
		for _, k := range group {
			if k == "" {
				continue
			}
			urlSet[k] = true
			if dec := decodedTerminal(k); dec != "" {
				urlSet[dec] = true
			}
		}
	}
	knownSet := map[string]bool{}
	for k := range srcSet {
		knownSet[k] = true
	}
	for k := range urlSet {
		knownSet[k] = true
	}
	var comps []string
	pathPart, queryPart, _ := strings.Cut(p, "?")
	fragPart := ""
	if hashIdx := strings.Index(pathPart, "#"); hashIdx >= 0 {
		fragPart = pathPart[hashIdx+1:]
		pathPart = pathPart[:hashIdx]
	}
	if hashIdx := strings.Index(queryPart, "#"); hashIdx >= 0 {
		fragPart = queryPart[hashIdx+1:]
		queryPart = queryPart[:hashIdx]
	}
	consider := func(raw string, queryContext bool) bool {
		if raw == "" {
			return true
		}
		if len(raw) > maxAttribCandidate {
			return false
		}
		// Raw exact match FIRST
		candidates := []string{raw}
		// BOTH decodings always (path
		if dec := decodedTerminal(raw); dec != raw {
			candidates = append(candidates, dec)
		}
		if decQ := decodedTerminal(raw, true); decQ != raw {
			candidates = append(candidates, decQ)
		}
		if trimmed := strings.TrimSuffix(raw, "/"); trimmed != raw && trimmed != "" {
			candidates = append(candidates, trimmed)
		}
		seenCand := map[string]bool{}
		// Positive credential match
		for _, cand := range candidates {
			if !knownSet[cand] || seenCand[cand] {
				continue
			}
			// Derived URL forms containing a credential-source form
			// attribute to the credential; credential-source forms
			// are NEVER suppressed by substring relationships.
			if !srcSet[cand] {
				contained := false
				for k := range srcSet {
					if !charge(len(cand) + len(k)) {
						return false
					}
					if len(k) >= 3 && strings.Contains(cand, k) {
						contained = true
						break
					}
				}
				if contained {
					continue
				}
			}
			seenCand[cand] = true
			comps = append(comps, cand)
		}
		// Embedded foreign credential: substring attribution with
		// span tracking. A shorter credential-source hit is
		// suppressed only for occurrences wholly inside a longer
		// matched span; independent occurrences still attribute.
		for _, cand := range candidates {
			type span struct {
				k          string
				start, end int
				src        bool
			}
			var spans []span
			for k := range knownSet {
				if len(k) < 3 {
					continue
				}
				off := 0
				for off < len(cand) {
					// Poll cancellation and REJECT unaffordable
					// scans BEFORE scanning the suffix.
					if ctx != nil && ctx.Err() != nil {
						return false
					}
					if *budget <= len(cand)-off {
						return false
					}
					if scanProbe != nil {
						scanProbe()
					}
					i := strings.Index(cand[off:], k)
					if i < 0 {
						// Final failed scan of the suffix.
						if !charge(len(cand) - off) {
							return false
						}
						break
					}
					// Each overlapping search is charged by the
					// distance it actually scanned.
					if !charge(i + len(k)) {
						return false
					}
					spans = append(spans, span{k, off + i, off + i + len(k), srcSet[k]})
					if len(spans) > 50000 {
						return false
					}
					off += i + 1
				}
			}
			// Bounded-work suppression: src spans grouped by key
			// length (longest first), each group sorted by start
			// with prefix max-end. A longer src span covers sp iff
			// some group above len(sp.k) has a start <= sp.start
			// with max end >= sp.end. Work is capped; on cap or
			// cancellation everything is attributed (fail-closed:
			// extra components can only refuse dispatch).
			srcSpans := make([]span, 0, len(spans))
			for _, sp := range spans {
				if sp.src {
					srcSpans = append(srcSpans, sp)
				}
			}
			srcByLen := map[int][]span{}
			for _, sp := range srcSpans {
				srcByLen[len(sp.k)] = append(srcByLen[len(sp.k)], sp)
			}
			lensDesc := make([]int, 0, len(srcByLen))
			for L := range srcByLen {
				lensDesc = append(lensDesc, L)
			}
			sort.Sort(sort.Reverse(sort.IntSlice(lensDesc)))
			prefixByLen := map[int][]int{}
			for L, grp := range srcByLen {
				sort.Slice(grp, func(i, j int) bool {
					if grp[i].start != grp[j].start {
						return grp[i].start < grp[j].start
					}
					return grp[i].end > grp[j].end
				})
				pm := make([]int, len(grp))
				for i, sp := range grp {
					if i == 0 || sp.end > pm[i-1] {
						pm[i] = sp.end
					} else {
						pm[i] = pm[i-1]
					}
				}
				srcByLen[L] = grp
				prefixByLen[L] = pm
			}
			coveredByLonger := func(sp span) bool {
				for _, L := range lensDesc {
					if L <= len(sp.k) {
						break
					}
					grp := srcByLen[L]
					idx := sort.Search(len(grp), func(i int) bool { return grp[i].start > sp.start }) - 1
					if idx >= 0 && prefixByLen[L][idx] >= sp.end {
						return true
					}
				}
				return false
			}
			srcKeySet := map[string]bool{}
			for _, sp := range srcSpans {
				srcKeySet[sp.k] = true
			}
			budgetLocal := *budget
			exceeded := false
			for _, sp := range spans {
				if budgetLocal <= 0 || (ctx != nil && ctx.Err() != nil) {
					exceeded = true
					break
				}
				suppressed := false
				if sp.src {
					// A search costs len(lensDesc) at most: check
					// affordability BEFORE doing it.
					if budgetLocal <= len(lensDesc) {
						return false
					}
					budgetLocal -= len(lensDesc)
					suppressed = coveredByLonger(sp)
				} else {
					for o := range srcKeySet {
						// Never subtract past zero and then compare:
						// reject when the comparison is unaffordable.
						if budgetLocal <= len(sp.k)+len(o) || (ctx != nil && ctx.Err() != nil) {
							return false
						}
						budgetLocal -= len(sp.k) + len(o)
						if strings.Contains(sp.k, o) {
							suppressed = true
							break
						}
					}
				}
				if !suppressed && !seenCand[sp.k] {
					seenCand[sp.k] = true
					comps = append(comps, sp.k)
				}
			}
			if exceeded {
				// fail closed: report incomplete, never attribute
				return false
			}
			// The final span can exhaust the budget without a next
			// iteration to notice it.
			if budgetLocal <= 0 || (ctx != nil && ctx.Err() != nil) {
				return false
			}
			*budget = budgetLocal
		}
		if !queryContext && catalogWord(decodedTerminal(raw)) {
			return true
		}
		for _, cand := range append(append(structuredForms(raw), structuredForms(decodedTerminal(raw))...), structuredForms(decodedTerminal(raw, true))...) {
			if cand == "" || !knownSet[cand] || seenCand[cand] {
				continue
			}
			if !srcSet[cand] {
				contained := false
				for k := range srcSet {
					if !charge(len(cand) + len(k)) {
						return false
					}
					if len(k) >= 3 && strings.Contains(cand, k) {
						contained = true
						break
					}
				}
				if contained {
					continue
				}
			}
			seenCand[cand] = true
			comps = append(comps, cand)
		}
		return true
	}
	for _, seg := range strings.Split(strings.TrimSuffix(pathPart, "/"), "/") {
		if !consider(seg, false) {
			return nil, false
		}
	}
	// Complete-path credential
	if !consider(strings.TrimSuffix(p, "/"), false) {
		return nil, false
	}
	if decPath := decodedTerminal(pathPart); decPath != pathPart {
		for _, seg := range strings.Split(strings.TrimSuffix(decPath, "/"), "/") {
			if !consider(seg, false) {
				return nil, false
			}
		}
	}
	if queryPart != "" {
		for _, pair := range strings.Split(queryPart, "&") {
			if !consider(pair, true) {
				return nil, false
			}
			if namePart, val, hasEq := strings.Cut(pair, "="); hasEq {
				if !consider(namePart, true) || !consider(val, true) {
					return nil, false
				}
			}
		}
	}
	if fragPart != "" {
		if !consider(fragPart, true) {
			return nil, false
		}
	}
	return comps, true
}
func harvestPathForms(s *sensSet, raw string) {
	addURLSec(s, raw)
	accumSec(s, pathTerminalForms(raw)...)
	accumSec(s, sensitiveForms(raw)...)
}
func (p *pluginState) withholdReport(report *RunReport, started time.Time, msg string) (*RunReport, error) {
	report.OK = false
	report.Written = false
	report.Providers = nil
	report.Warnings = nil
	report.ConfigPath = ""
	report.Backup = ""
	report.Error = msg
	report.DurationMS = time.Since(started).Milliseconds()
	p.storeRep(report)
	return report, errors.New(report.Error)
}
func provListed(providers []string, name string) bool {
	for _, item := range providers {
		if strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}
func docWideHarvestForms(cfg Config) []string {
	doc, errLoad := loadDoc(cfg.ConfigPath)
	if errLoad != nil || doc == nil {
		return cfgCredForms(cfg)
	}
	provs, errProvs := doc.providers()
	if errProvs != nil {
		return cfgCredForms(cfg)
	}
	forms := cfgCredForms(cfg)
	for _, prov := range provs {
		if f, _ := harvestCredForms(prov.node); f != nil {
			forms = append(forms, f...)
		}
	}
	return forms
}
func (p *pluginState) runSync(ctx context.Context, opts syncOpts) (*RunReport, error) {
	// sensRun ownership: ONLY the
	if ctx != nil {
		select {
		case <-ctx.Done():
			report := &RunReport{DryRun: opts.DryRun, StartedAt: time.Now().UTC().Format(time.RFC3339), Error: ctx.Err().Error()}
			p.storeRepWith(report, newSens())
			return report, ctx.Err()
		default:
		}
	}
	acquired := make(chan struct{})
	go func() {
		globalMu.Lock()
		close(acquired)
	}()
	if ctx != nil {
		select {
		case <-ctx.Done():
			go func() { <-acquired; globalMu.Unlock() }()
			report := &RunReport{DryRun: opts.DryRun, StartedAt: time.Now().UTC().Format(time.RFC3339), Error: ctx.Err().Error()}
			p.storeRepWith(report, newSens())
			return report, ctx.Err()
		case <-acquired:
		}
	} else {
		<-acquired
	}
	defer globalMu.Unlock()
	started := time.Now().UTC()
	p.mu.Lock()
	// resolution may fail before
	p.sensVerified = false
	cfg := p.cfg
	p.mu.Unlock()
	cfg = cfg.withDefaults()
	resolvedPath, errResolve := resPath(cfg.ConfigPath)
	// Run-mask state exists BEFORE
	runMaskEarly := newSens()
	p.mu.Lock()
	if p.sensNow != nil {
		runMaskEarly = p.sensNow.cloneWithFlags()
	}
	p.sensNow = runMaskEarly
	p.mu.Unlock()
	accumSec(runMaskEarly, cfgCredForms(cfg)...)
	if errResolve != nil {
		report := &RunReport{
			DryRun:    opts.DryRun,
			StartedAt: started.Format(time.RFC3339),
			Mode:      cfg.Mode,
			Fields:    append([]string(nil), cfg.Fields...),
			Error:     scrubScalar("cannot locate config.yaml: set config_path", runMaskEarly.list()),
		}
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRepWith(report, newSens())
		return report, errors.New(report.Error)
	}
	cfg.ConfigPath = resolvedPath
	if opts.Provider != "" {
		if pathCredKnown(cfg.UpstreamModelsPath, docWideHarvestForms(cfg)) && !provListed(cfg.Providers, opts.Provider) {
			scopeErr := errors.New("provider selection rejected: credential-bearing path scoped to configured provider(s)")
			report := &RunReport{DryRun: opts.DryRun, StartedAt: started.Format(time.RFC3339), Mode: cfg.Mode, Fields: append([]string(nil), cfg.Fields...), Error: scopeErr.Error()}
			report.DurationMS = time.Since(started).Milliseconds()
			p.storeRepWith(report, newSens())
			return report, scopeErr
		}
		cfg.Providers = []string{opts.Provider}
	}
	report := &RunReport{
		DryRun:     opts.DryRun,
		StartedAt:  started.Format(time.RFC3339),
		ConfigPath: "",
		Mode:       cfg.Mode,
		Fields:     append([]string(nil), cfg.Fields...),
	}
	// Run-local masking set: every
	runMask := newSens()
	accumSec(runMask, runMaskEarly.list()...)
	inheritedOverflow := runMaskEarly.overflowed()
	inheritedIncomplete := runMaskEarly.incompleteState()
	if inheritedOverflow {
		runMask.overflow = true
	}
	if inheritedIncomplete {
		runMask.markIncomplete()
	}
	p.mu.Lock()
	p.sensNow = runMask
	p.sensVerified = false
	p.mu.Unlock()
	// Every exit path: mask,
	runOwn := newSens()
	accumSec(runOwn, cfgCredForms(cfg)...)
	completed := false
	defer func() {
		p.maskRun(report)
		if !completed {
			p.mu.Lock()
			if p.sensNow == nil {
				p.sensNow = runOwn
			} else if p.sensNow != runOwn {
				union := p.sensNow.cloneWithFlags()
				union.addAll(runOwn)
				p.sensNow = union
			}
			p.mu.Unlock()
		}
		p.mu.Lock()
		if p.sensRun == runOwn {
			p.sensRun = nil
			p.sensTrust = false
		}
		p.mu.Unlock()
	}()
	var freshOverflow, harvestIncomplete bool
	p.mu.Lock()
	p.sensRun = runOwn
	p.mu.Unlock()
	var ownForms []string
	publishFresh := func() {
		accumSec(runOwn, cfg.APIKey)
		accumSec(runOwn, cfgCredForms(cfg)...)
		report.ConfigPath = cfg.ConfigPath
		completed = true
		p.mu.Lock()
		p.sensNow = runOwn
		p.mu.Unlock()
	}
	// Seed known plugin credentials
	accumSec(runOwn, cfg.APIKey)
	for _, ovr := range cfg.APIKeys {
		accumSec(runOwn, ovr)
	}
	for _, mp := range cfg.ModelsPaths {
		harvestPathForms(runOwn, mp)
	}
	if cfg.UpstreamModelsPath != "" {
		harvestPathForms(runOwn, cfg.UpstreamModelsPath)
	}
	doc, errLoad := loadDoc(cfg.ConfigPath)
	if errLoad != nil {
		report.Error = scrubScalar(sanitizeFSError(errLoad), runOwn.list())
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errors.New(report.Error)
	}
	if errNames := validatePathNames(cfg.ModelsPaths); errNames != nil {
		report.Error = errNames.Error()
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errNames
	}
	if errDoc := docPathNames(doc); errDoc != nil {
		report.Error = errDoc.Error()
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errDoc
	}
	report.ConfigHashBefore = doc.hash
	providers, errProviders := doc.providers()
	if errProviders != nil {
		report.Error = errProviders.Error()
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errProviders
	}
	if len(providers) == 0 {
		report.Error = "no openai-compatibility providers found in config"
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errors.New(report.Error)
	}
	nameCounts := make(map[string]int, len(providers))
	anyUnaccounted := false
	for _, prov := range providers {
		nameCounts[foldName(prov.name)]++
		if prov.unaccounted {
			anyUnaccounted = true
		}
	}
	// URL-form provenance precomputed for ALL providers before the
	// fetch loop, so attribution does not depend on iteration order.
	// A URL form confers ownership only when it is not another
	// provider's credential-source form (a foreign key embedded in
	// this provider's declared URL never legitimizes dispatch).
	// Provenance is keyed by provider ROW (slice index), never by
	// folded name: duplicate-name rows cannot borrow each other's
	// URL-derived ownership.
	provCredForms := make([][]string, len(providers))
	docCredForms := []string{}
	for i, prov := range providers {
		cf := credSecrets(provCreds(prov.node))
		if hf, _ := harvestCredForms(prov.node); hf != nil {
			cf = append(cf, hf...)
		}
		if ovr := cfg.keyOverride(prov.name); ovr != "" {
			cf = append(cf, ovr)
		}
		provCredForms[i] = cf
		docCredForms = append(docCredForms, cf...)
	}
	// Legacy api_key (possibly shadowed by an override) is still a
	// declared credential: inventory for attribution; ownership
	// only via the effective override path.
	if cfg.APIKey != "" {
		docCredForms = append(docCredForms, cfg.APIKey)
	}
	// Overrides for ABSENT/renamed providers are still credentials:
	// they join the source inventory (attribution) but are granted
	// ownership to no provider.
	{
		matched := map[string]bool{}
		for _, prov := range providers {
			matched[foldName(prov.name)] = true
		}
		for name, key := range cfg.APIKeys {
			if !matched[foldName(name)] && key != "" {
				docCredForms = append(docCredForms, key)
			}
		}
	}
	// ONE canonical index after ALL credential sources are
	// collected: filtering and dispatch decode the same inventory.
	docCredSet := map[string]bool{}
	for _, f := range docCredForms {
		docCredSet[f] = true
		if dec := decodedTerminal(f); dec != "" {
			docCredSet[dec] = true
		}
	}
	provURLForms := make([][]string, len(providers))
	docURLForms := []string{}
	for i, prov := range providers {
		forms := []string{}
		if bu := scalarV(mapLk(prov.node, "base-url")); bu != "" {
			forms = append(forms, urlSec(bu)...)
			forms = append(forms, pathTerminalForms(bu)...)
		}
		ownCredSet := map[string]bool{}
		for _, f := range provCredForms[i] {
			ownCredSet[f] = true
			if dec := decodedTerminal(f); dec != "" {
				ownCredSet[dec] = true
			}
		}
		filtered := forms[:0]
		for _, f := range forms {
			if len(f) < 3 {
				continue
			}
			// Canonical comparison: an escaped spelling of a
			// foreign credential must not survive the filter and
			// then decode into ownership downstream.
			if (docCredSet[f] || docCredSet[decodedTerminal(f)]) && !ownCredSet[f] && !ownCredSet[decodedTerminal(f)] {
				continue
			}
			filtered = append(filtered, f)
		}
		provURLForms[i] = filtered
		docURLForms = append(docURLForms, filtered...)
	}
	// Identity accounting must be
	scopedRoutingOK := !anyUnaccounted
	harvestIncomplete = false
	ownForms = cfgCredForms(cfg)
	changedTot := 0
	var pending []pendingChange
	selectedProviders := 0
	fetchedProviders := 0
	upFails := []string{}
	selectedIdx := map[int]bool{}
	accumOwn := func(forms ...string) {
		accumSec(runOwn, forms...)
		ownForms = append(ownForms, forms...)
	}
	for _, prov := range providers {
		if forms, complete := harvestCredForms(prov.node); complete {
			accumOwn(forms...)
		} else {
			runOwn.markIncomplete()
			harvestIncomplete = true
			accumOwn(forms...)
		}
		accumOwn(credSecrets(provCreds(prov.node))...)
		// Group proxy credentials are
		if gp := provProxyDecoded(prov.node); gp != "" {
			forms, pOver := proxyFormsFlag(gp)
			accumSec(runOwn, forms...)
			if pOver {
				runOwn.markURLOver()
			}
		}
		// Proxy harvesting overflow
		for _, c := range provCreds(prov.node) {
			if c.proxyURL != "" {
				_, pOver := proxyFormsFlag(c.proxyURL)
				if pOver {
					runOwn.markURLOver()
				}
			}
		}
		for _, hv := range prodHeadersSeeds(prov.node) {
			accumOwn(hdrForms(hv)...)
		}
		if ovr := cfg.keyOverride(prov.name); ovr != "" {
			accumOwn(ovr)
		}
		// Base URLs and credential-bearing
		if bu := scalarV(mapLk(prov.node, "base-url")); bu != "" {
			addURLSec(runOwn, bu)
			accumSec(runOwn, pathTerminalForms(bu)...)
		}
		for _, candidate := range cfg.pathCand(prov.name) {
			harvestPathForms(runOwn, candidate)
		}
	}
	accumSec(runOwn, cfg.APIKey)
	for _, ovr := range cfg.APIKeys {
		accumSec(runOwn, ovr)
	}
	for _, mp := range cfg.ModelsPaths {
		harvestPathForms(runOwn, mp)
	}
	if cfg.UpstreamModelsPath != "" {
		harvestPathForms(runOwn, cfg.UpstreamModelsPath)
	}
	freshOverflow = runOwn.overflowed()
	if harvestIncomplete || freshOverflow || runOwn.incompleteState() {
		msg := "credential set exceeded safe limits; diagnostics withheld"
		if harvestIncomplete {
			msg = "credential harvesting incomplete; diagnostics withheld"
		}
		return p.withholdReport(report, started, msg)
	}
	p.mu.Lock()
	p.sensTrust = true
	p.sensVerified = true
	p.mu.Unlock()
	for provIdx, prov := range providers {
		if prov.unsafe {
			prep := ProviderReport{Name: "***"}
			prep.Skipped = "provider identity is not a plain scalar (yaml alias); skipped for safety"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "provider identity uses a yaml alias; skipped for safety")
			continue
		}
		if !cfg.wantsProv(prov.name) {
			continue
		}
		selectedProviders++
		prep := ProviderReport{Name: maskName(prov.name)}
		if hasUnsafeAlias(prov.node) {
			prep.Skipped = "provider uses yaml anchors/aliases; skipped for safety"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "yaml anchors/aliases in provider "+maskName(prov.name)+"; skipped for safety")
			continue
		}
		disabledNode, disabledUnresolved := mapLkState(prov.node, "disabled")
		disabledVal, disabledResolved := isTruthyState(disabledNode)
		if !disabledResolved || disabledUnresolved {
			prep.Skipped = "provider disabled policy unresolved; skipped for safety"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "unresolved yaml merge policy for provider "+maskName(prov.name)+"; skipped for safety")
			continue
		}
		if disabledVal && !cfg.IncludeDisabled {
			prep.Skipped = "provider disabled (set include_disabled to sync it)"
			report.Providers = append(report.Providers, prep)
			continue
		}
		if prov.models == nil || prov.models.Kind != yaml.SequenceNode {
			prep.Skipped = "provider has no models list"
			report.Providers = append(report.Providers, prep)
			continue
		}
		if aliasPresent(prov) {
			prep.Skipped = "model list uses yaml anchors/aliases; skipped for safety"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "yaml anchors/aliases in the model list of "+maskName(prov.name)+"; that provider was skipped")
			continue
		}
		creds, credsUnresolved := provCredsState(prov.node)
		if credsUnresolved {
			prep.Skipped = "provider credential routing policy unresolved; skipped for safety"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "unresolved proxy routing policy for provider "+maskName(prov.name)+"; skipped for safety")
			continue
		}
		// URL-form provenance precomputed for all providers above.
		ownURLForms := provURLForms[provIdx]
		credentialPath := false
		docWideForms := append(append([]string{}, ownForms...), docURLForms...)
		for _, candidate := range cfg.pathCand(prov.name) {
			if pathCredKnown(candidate, docWideForms) {
				credentialPath = true
				break
			}
		}
		foreignPath := false
		for _, candidate := range cfg.pathCand(prov.name) {
			hdrOwn := append([]string{}, ownURLForms...)
			for _, hv := range prodHeadersSeeds(prov.node) {
				hdrOwn = append(hdrOwn, hdrForms(hv)...)
			}
			if !provOwnsCredentialPathCtx(ctx, cfg, prov.name, creds, candidate, docCredForms, docURLForms, hdrOwn) {
				foreignPath = true
				break
			}
			if baseURL := scalarV(mapLk(prov.node, "base-url")); baseURL != "" {
				if joined, errJoin := modelsURL(baseURL, candidate); errJoin == nil {
					if u, errU := url.Parse(joined); errU == nil {
						effective := u.EscapedPath()
						if u.RawQuery != "" {
							effective += "?" + u.RawQuery
						}
						if !provOwnsCredentialPathCtx(ctx, cfg, prov.name, creds, effective, docCredForms, docURLForms, hdrOwn) {
							foreignPath = true
							break
						}
					}
				}
			}
		}
		if foreignPath {
			prep.Skipped = "credential-bearing models path belongs to another provider; skipped for safety"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "credential-bearing models path for "+maskName(prov.name)+" skipped for safety")
			continue
		}
		if ovr := cfg.keyOverride(prov.name); ovr != "" {
			if !scopedRoutingOK || nameCounts[foldName(prov.name)] != 1 {
				prep.Skipped = "duplicate provider name; key override is ambiguous"
				report.Providers = append(report.Providers, prep)
				report.Warnings = append(report.Warnings, "duplicate provider name "+maskName(prov.name)+"; key override skipped for safety")
				continue
			}
			accumSec(runOwn, credSecrets(creds)...)
			accumSec(runOwn, ovr)
			creds = []provCred{{apiKey: ovr, proxyURL: provProxyDecoded(prov.node)}}
		} else if credentialPath && (!scopedRoutingOK || nameCounts[foldName(prov.name)] != 1) {
			prep.Skipped = "duplicate provider name; credential-bearing models path is ambiguous"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "duplicate provider name "+maskName(prov.name)+"; credential-bearing models path skipped for safety")
			continue
		} else if len(creds) == 0 {
			creds = []provCred{{proxyURL: provProxy(prov.node)}}
		}
		headers, errHeaders := provHeaders(prov.node)
		if errHeaders != nil {
			prep.Skipped = "provider headers policy is malformed or ambiguous; skipped for safety"
			report.Providers = append(report.Providers, prep)
			report.Warnings = append(report.Warnings, "ambiguous provider headers for "+maskName(prov.name)+"; skipped for safety")
			continue
		}
		baseURL := scalarV(mapLk(prov.node, "base-url"))
		var upstream []upModel
		var errFetch error
		runSec := newSens()
		// Fresh-run budget only:
		runSec.addAll(runOwn)
		for _, c := range creds {
			accumSec(runSec, c.apiKey)
		}
		accumSec(runOwn, credSecrets(creds)...)
		// Ownership policy for every outbound request (initial,
		// redirect hops, pagination): enforced in fetch layer.
		ownPolicy := func(u string) bool {
			// Duplicate-name rows never confer URL-derived
			// ownership: the shared identity cannot vouch for a row.
			var hdrOwn []string
			if nameCounts[foldName(prov.name)] == 1 {
				hdrOwn = append(hdrOwn, provURLForms[provIdx]...)
			}
			for _, hv := range prodHeadersSeeds(prov.node) {
				hdrOwn = append(hdrOwn, hdrForms(hv)...)
			}
			// Userinfo is a credential the ownership check never
			// evaluated (Go turns redirect userinfo into Basic auth).
			if parsedU, errU := url.Parse(u); errU == nil && parsedU.User != nil {
				return false
			}
			// Ownership is judged on path+query (never the
			// authority), matching the pre-dispatch check.
			eff := u
			if parsedU, errU := url.Parse(u); errU == nil && parsedU.Host != "" {
				eff = parsedU.EscapedPath()
				if parsedU.RawQuery != "" {
					eff += "?" + parsedU.RawQuery
				}
			}
			return provOwnsCredentialPathCtx(ctx, cfg, prov.name, creds, eff, docCredForms, docURLForms, hdrOwn)
		}
		for _, modelsPath := range cfg.pathCand(prov.name) {
			upstream, errFetch = fetchAccumPol(ctx, cfg, baseURL, creds, headers, modelsPath, runSec, ownPolicy, func() { runOwn.addAll(runSec) })
			runOwn.addAll(runSec)
			if errFetch == nil {
				// Credential-aware endpoint
				prep.Endpoint = redactPathKnown(modelsPath, ownForms, runOwn.list())
				break
			}
			var statusErr *upStatusErr
			if errors.As(errFetch, &statusErr) && (statusErr.Code == http.StatusNotFound || statusErr.Code == http.StatusMethodNotAllowed) {
				continue
			}
			break
		}
		runMask.addAll(runSec)
		runOwn.addAll(runSec)
		if errors.Is(errFetch, errSensOverflow) || runOwn.overflowed() {
			// Harvesting overflow is
			report.OK = false
			report.Written = false
			report.Providers = nil
			report.Warnings = nil
			report.Error = "credential set exceeded safe limits; diagnostics withheld"
			report.DurationMS = time.Since(started).Milliseconds()
			p.storeRep(report)
			return report, errSensOverflow
		}
		if runOwn.incompleteState() {
			// Incomplete harvest (e.g.
			return p.withholdReport(report, started, "credential harvesting incomplete; diagnostics withheld")
		}
		if errFetch != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				report.Error = ctxErr.Error()
				report.DurationMS = time.Since(started).Milliseconds()
				p.storeRep(report)
				return report, ctxErr
			}
			prep.UpstreamErr = errFetch.Error()
			upFails = append(upFails, maskName(prov.name))
			for _, modelNode := range prov.models.Content {
				if isBareModelEntry(modelNode) {
					prep.BareEntries = append(prep.BareEntries, modelIdent(modelNode))
				}
			}
			report.Providers = append(report.Providers, prep)
			continue
		}
		fetchedProviders++
		selectedIdx[prov.index] = true
		prep.Upstream = len(upstream)
		prep.Configured = len(prov.models.Content)
		index := buildIdx(upstream)
		for _, modelNode := range prov.models.Content {
			if modelNode.Kind != yaml.MappingNode {
				continue
			}
			name := scalarV(mapLk(modelNode, "name"))
			alias := scalarV(mapLk(modelNode, "alias"))
			ident := name
			if ident == "" {
				ident = alias
			}
			bare := isBareModelEntry(modelNode)
			var match *upModel
			if found, okMatch := index.lookup(name, alias); okMatch {
				prep.Matched++
				match = &found
			} else if !bare {
				prep.Unmatched = append(prep.Unmatched, ident)
				continue
			}
			if bare {
				prep.BareEntries = append(prep.BareEntries, ident)
			}
			proposals := computeProposals(modelNode, match, cfg)
			if len(proposals) == 0 {
				continue
			}
			pending = append(pending, pendingChange{
				providerIdx: len(report.Providers),
				modelNode:   modelNode,
				ident:       ident,
				alias:       alias,
				proposals:   proposals,
			})
		}
		report.Providers = append(report.Providers, prep)
	}
	for _, prep := range report.Providers {
		if len(prep.BareEntries) == 0 {
			continue
		}
		report.Warnings = append(report.Warnings, "provider "+prep.Name+": model entries with only a name ("+
			strings.Join(prep.BareEntries, ", ")+"); add alias+display-name per model")
	}
	{
		finalSecrets := runOwn.list()
		finalNumForms := numericForms(finalSecrets)
		for _, pc := range pending {
			if pc.providerIdx < 0 || pc.providerIdx >= len(report.Providers) {
				continue
			}
			prep := &report.Providers[pc.providerIdx]
			var applied []FieldChange
			for _, prop := range pc.proposals {
				if contaminatedValueForms(prop.After, finalSecrets, finalNumForms) {
					continue
				}
				applyProposal(pc.modelNode, prop)
				applied = append(applied, prop)
			}
			if len(applied) == 0 {
				continue
			}
			prep.Changed++
			prep.FieldCount += len(applied)
			prep.Changes = append(prep.Changes, ModelChange{Name: pc.ident, Alias: pc.alias, Fields: applied})
			changedTot += len(applied)
		}
	}
	if runOwn.overflowed() || harvestIncomplete || runOwn.incompleteState() {
		return p.withholdReport(report, started, "credential set exceeded safe limits; diagnostics withheld")
	}
	if afterFetch != nil {
		afterFetch()
	}
	if selectedProviders == 0 {
		report.OK = false
		if len(cfg.Providers) > 0 {
			// Mask each configured name
			masked := make([]string, 0, len(cfg.Providers))
			for _, name := range cfg.Providers {
				masked = append(masked, maskViewName(name, runOwn.list()))
			}
			report.Error = "no provider matched the configured names: " + strings.Join(masked, ", ")
		} else {
			report.Error = "no eligible openai-compatibility provider found in config"
		}
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errNoProviderMatched
	}
	if len(upFails) > 0 {
		report.Warnings = append(report.Warnings, "upstream model list fetch failed for: "+strings.Join(upFails, ", "))
		if fetchedProviders == 0 {
			report.OK = false
			report.Error = "all selected fetches failed; nothing written"
			report.ChangedFields = changedTot
			report.DurationMS = time.Since(started).Milliseconds()
			p.storeRep(report)
			return report, errors.New(report.Error)
		}
	}
	if changedTot == 0 {
		if ctxErr := ctx.Err(); ctxErr != nil {
			report.OK = false
			report.Error = ctxErr.Error()
			report.DurationMS = time.Since(started).Milliseconds()
			p.storeRep(report)
			return report, ctxErr
		}
		report.OK = true
		report.ChangedFields = 0
		report.DurationMS = time.Since(started).Milliseconds()
		publishFresh()
		p.storeRep(report)
		return report, nil
	}
	newRaw, errEncode := doc.encode()
	if errEncode != nil {
		report.Error = errEncode.Error()
		report.OK = false
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errEncode
	}
	if errValidate := validD(doc.raw, newRaw, cfg, selectedIdx); errValidate != nil {
		report.Error = errValidate.Error()
		report.OK = false
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, errValidate
	}
	sum := sha256.Sum256(newRaw)
	report.ConfigHashAfter = hex.EncodeToString(sum[:])
	report.ChangedFields = changedTot
	if ctxErr := ctx.Err(); ctxErr != nil {
		report.OK = false
		report.Error = ctxErr.Error()
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, ctxErr
	}
	report.OK = true
	if opts.DryRun {
		report.DurationMS = time.Since(started).Milliseconds()
		publishFresh()
		p.storeRep(report)
		return report, nil
	}
	if befWrite != nil {
		befWrite()
	}
	backup, errWrite := writeAt(ctx, cfg, doc, newRaw)
	if errWrite != nil {
		report.OK = false
		// Backup locator is published
		if backup != "" {
			report.Backup = scrubScalar(backup, runOwn.list())
		}
		typedErr := typedWriteError(ctx, errWrite)
		report.WriteOutcome = writeOutcomeCode(errWrite)
		if backup != "" {
			sc := scrubScalar(backup, runOwn.list())
			if sc == "" {
				sc = scrubScalar(filepath.Base(backup), runOwn.list())
			}
			report.Backup = sc
		}
		safeErr := scrubScalar(sanitizeWriteError(typedErr), runOwn.list())
		report.Error = safeErr
		report.DurationMS = time.Since(started).Milliseconds()
		p.storeRep(report)
		return report, typedErr
	}
	report.Written = true
	report.Backup = backup
	publishFresh()
	noteOwnWrite(cfg.ConfigPath, report.ConfigHashAfter)
	histPath := report.ConfigPath + histS
	// Mask BEFORE persistence:
	p.maskRun(report)
	if errHistory := recordHistory(histPath, report); errHistory != nil {
		const warning = "config written; history not saved"
		report.Warnings = append(report.Warnings, warning)
		// Log only the safe category:
		fmt.Printf("[model-transparency] %s (%s)\n", warning, sanitizeFSError(errHistory))
	}
	report.DurationMS = time.Since(started).Milliseconds()
	p.storeRep(report)
	return report, nil
}
func yamlIntValue(n *yaml.Node) (int64, bool) {
	n = derefNode(n)
	if n == nil || n.Kind != yaml.ScalarNode {
		return 0, false
	}
	if n.Tag == "!!str" || n.Tag == "!!bool" {
		return 0, false
	}
	if n.Tag == "!!float" {
		// Exact decimal integrality
		return exactDecimalInt(n.Value)
	}
	var v int64
	if err := n.Decode(&v); err != nil {
		return 0, false
	}
	return v, true
}
func contaminatedValue(value any, secrets []string) bool {
	return contaminatedValueForms(value, secrets, nil)
}

// contaminatedValueForms is contaminatedValue with numeric forms
// precomputed once per credential-set snapshot.
func contaminatedValueForms(value any, secrets []string, numForms map[string]bool) bool {
	switch t := value.(type) {
	case string:
		return containsAnySecret(t, secrets)
	case []string:
		for _, e := range t {
			if containsAnySecret(e, secrets) {
				return true
			}
		}
	case int64:
		// Exact numeric reflection
		if t != 0 {
			if numForms == nil {
				numForms = numericForms(secrets)
			}
			if numForms[strconv.FormatInt(t, 10)] {
				return true
			}
		}
	}
	return false
}

type pendingChange struct {
	providerIdx int // position in report.Providers (assigned at collection)
	modelNode   *yaml.Node
	ident       string
	alias       string
	proposals   []FieldChange
}

func malformedExisting(n *yaml.Node, wantSeq bool) bool {
	n = derefNode(n)
	if n == nil || n.Tag == "!!null" {
		return false
	}
	if wantSeq {
		if n.Kind != yaml.SequenceNode {
			return true
		}
		for _, el := range n.Content {
			elD := derefNode(el)
			if elD == nil || elD.Kind != yaml.ScalarNode || elD.Tag != "!!str" {
				return true
			}
		}
		return false
	}
	return n.Kind != yaml.ScalarNode
}
func computeProposals(model *yaml.Node, up *upModel, cfg Config) []FieldChange {
	var changes []FieldChange
	if up != nil {
		for _, field := range cfg.Fields {
			target := up.valueFor(field)
			if target == nil {
				continue
			}
			switch field {
			case "display-name":
				current := mapLk(model, "display-name")
				if malformedExisting(current, false) && !cfg.overwrites("display-name") {
					continue
				}
				if current != nil && scalarV(current) != "" && !cfg.overwrites("display-name") {
					continue
				}
				value := target.(string)
				if current != nil && scalarV(current) == value {
					continue
				}
				changes = append(changes, FieldChange{Field: field, Before: scalarV(current), After: value})
			case "max-context-length":
				current := mapLk(model, "max-context-length")
				if current != nil {
					curD := derefNode(current)
					if curD != nil && curD.Tag != "!!null" {
						if _, numOK := yamlIntValue(current); !numOK && !cfg.overwrites("max-context-length") {
							continue
						}
					}
				}
				if malformedExisting(current, false) && !cfg.overwrites("max-context-length") {
					continue
				}
				existing, existingOK := yamlIntValue(current)
				if existingOK && existing > 0 && !cfg.overwrites("max-context-length") {
					continue
				}
				value := target.(int64)
				if existing == value {
					continue
				}
				changes = append(changes, FieldChange{Field: field, Before: existing, After: value})
			case "input-modalities", "output-modalities":
				current := mapLk(model, field)
				if malformedExisting(current, true) && !cfg.overwrites(field) {
					continue
				}
				existing := scalarSeq(current)
				if len(existing) > 0 && !cfg.overwrites(field) {
					continue
				}
				value := target.([]string)
				if sameStrings(existing, value) && !malformedExisting(current, true) {
					continue
				}
				changes = append(changes, FieldChange{Field: field, Before: existing, After: value})
			case "thinking":
				current, curUn := mapLkState(model, "thinking")
				if curUn {
					continue
				}
				if current != nil {
					curD := derefNode(current)
					if curD == nil || (curD.Tag != "!!null" && curD.Kind != yaml.MappingNode) {
						if !cfg.overwrites("thinking") {
							continue
						}
					}
				}
				var existingLevels []string
				levelsMalformed := false
				if current != nil {
					var levelsNode *yaml.Node
					if curD := derefNode(current); curD != nil && curD.Kind != yaml.MappingNode && curD.Tag != "!!null" {
						// repair only under overwrite
						if !cfg.overwrites("thinking") {
							continue
						}
					} else {
						var levUn bool
						levelsNode, levUn = mapLkState(current, "levels")
						if levUn {
							continue
						}
					}
					if levelsNode != nil {
						levelsNode = derefNode(levelsNode)
						if levelsNode.Kind != yaml.SequenceNode {
							if !cfg.overwrites("thinking") {
								continue
							}
						} else {
							malformed := false
							for _, el := range levelsNode.Content {
								if derefNode(el) == nil || derefNode(el).Kind != yaml.ScalarNode || derefNode(el).Tag != "!!str" {
									malformed = true
									break
								}
							}
							if malformed {
								levelsMalformed = true
							}
							if malformed && !cfg.overwrites("thinking") {
								continue
							}
						}
					}
					existingLevels = scalarSeq(levelsNode)
				}
				if current != nil && current.Kind == yaml.MappingNode && len(existingLevels) > 0 && !cfg.overwrites("thinking") {
					continue
				}
				if current != nil && current.Kind == yaml.ScalarNode && current.Tag == "!!null" {
					current = nil
				}
				value := target.([]string)
				if sameStrings(existingLevels, value) && !levelsMalformed {
					continue
				}
				changes = append(changes, FieldChange{Field: "thinking.levels", Before: existingLevels, After: value})
			}
		}
	}
	alreadyProposed := map[string]bool{}
	for _, ch := range changes {
		alreadyProposed[ch.Field] = true
	}
	_ = alreadyProposed
	if isBareModelEntry(model) {
		name := scalarV(mapLk(model, "name"))
		if alias := scalarV(mapLk(model, "alias")); alias == "" && name != "" && !alreadyProposed["alias"] {
			changes = append(changes, FieldChange{Field: "alias", Before: "", After: name})
		}
		if cfg.hasField("display-name") && !alreadyProposed["display-name"] {
			if current := scalarV(mapLk(model, "display-name")); current == "" {
				value := name
				if up != nil {
					if upstreamName, ok := up.valueFor("display-name").(string); ok && upstreamName != "" {
						value = upstreamName
					}
				}
				if value != "" {
					changes = append(changes, FieldChange{Field: "display-name", Before: "", After: value})
				}
			}
		}
	}
	return changes
}
func applyProposal(model *yaml.Node, prop FieldChange) {
	switch prop.Field {
	case "display-name":
		setMap(model, "display-name", newScalar(prop.After.(string), "!!str"))
	case "max-context-length":
		setMap(model, "max-context-length", newScalar(strconv.FormatInt(prop.After.(int64), 10), "!!int"))
	case "input-modalities", "output-modalities":
		setMap(model, prop.Field, newStringSeq(anyList(prop.After)))
	case "thinking.levels":
		thinking := mapLk(model, "thinking")
		if thinking == nil || thinking.Kind != yaml.MappingNode {
			thinking = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
		setMap(thinking, "levels", newStringSeq(anyList(prop.After)))
		setMap(model, "thinking", thinking)
	case "alias":
		setMap(model, "alias", newScalar(prop.After.(string), "!!str"))
	}
}
func anyList(v any) []string {
	if l, ok := v.([]string); ok {
		return l
	}
	return nil
}
func applyFlds(model *yaml.Node, up upModel, cfg Config, secrets ...[]string) []FieldChange {
	var secretForms []string
	for _, ss := range secrets {
		secretForms = append(secretForms, ss...)
	}
	secretNumForms := numericForms(secretForms)
	var applied []FieldChange
	for _, prop := range computeProposals(model, &up, cfg) {
		if contaminatedValueForms(prop.After, secretForms, secretNumForms) {
			continue
		}
		applyProposal(model, prop)
		applied = append(applied, prop)
	}
	return applied
}
func isBareModelEntry(model *yaml.Node) bool {
	if model == nil || model.Kind != yaml.MappingNode {
		return false
	}
	if scalarV(mapLk(model, "alias")) != "" {
		return false
	}
	for i := 0; i+1 < len(model.Content); i += 2 {
		if model.Content[i].Value != "name" {
			return false
		}
	}
	return scalarV(mapLk(model, "name")) != ""
}
func modelIdent(model *yaml.Node) string {
	if name := scalarV(mapLk(model, "name")); name != "" {
		return name
	}
	return scalarV(mapLk(model, "alias"))
}
func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func validD(oldRaw, newRaw []byte, cfg Config, allowedProviders map[int]bool) error {
	var oldMap, newMap map[string]any
	if err := yaml.Unmarshal(oldRaw, &oldMap); err != nil {
		return fmt.Errorf("re-parse original config: %s", sanitizeYAMLError(err))
	}
	if err := yaml.Unmarshal(newRaw, &newMap); err != nil {
		return fmt.Errorf("encode produced invalid yaml: %s", sanitizeYAMLError(err))
	}
	paths := make([]diffPath, 0, 32)
	collectDiff(nil, oldMap, newMap, &paths, 0)
	authBase := 1 // legacy root: openai-compatibility.<idx>.*
	if _, present := oldMap["api-keys"]; present {
		authBase = 2 // api-keys.openai-compatibility.<idx>.*
	}
	allowed := map[string]bool{
		"display-name":       cfg.hasField("display-name"),
		"max-context-length": cfg.hasField("max-context-length"),
		"input-modalities":   cfg.hasField("input-modalities"),
		"output-modalities":  cfg.hasField("output-modalities"),
		"thinking":           cfg.hasField("thinking"),
		"alias":              true,
	}
	unexp := make([]diffPath, 0)
	aliasUnexp := false
	for _, path := range paths {
		if malformedFieldRoot(oldMap, path, allowed, allowedProviders, authBase) && !cfg.overwrites(path[fieldRootIndex(authBase)]) {
			unexp = append(unexp, path)
			continue
		}
		if !pathAllowed(path, allowed, allowedProviders, authBase) || !compositeShapeOK(newMap, path) {
			if !compositeAuthorized(oldMap, newMap, path, allowed, allowedProviders, authBase, cfg) {
				unexp = append(unexp, path)
				if path.last() == "alias" {
					aliasUnexp = true
				}
				continue
			}
		}
		if path.last() == "alias" && !aliasIsName(newMap, path) {
			unexp = append(unexp, path)
			aliasUnexp = true
		}
	}
	if len(unexp) > 0 {
		// Never embed the paths: they
		if aliasUnexp {
			return fmt.Errorf("refusing to write: %d unexpected config change(s), including alias", len(unexp))
		}
		return fmt.Errorf("refusing to write: %d unexpected config change(s)", len(unexp))
	}
	return nil
}
func fieldRootIndex(authBase int) int { return authBase + 3 }
func malformedFieldRoot(oldMap map[string]any, parts diffPath, allowed map[string]bool, allowedProviders map[int]bool, authBase int) bool {
	if len(parts) <= authBase+3 {
		return false
	}
	base := authBase
	if base == 2 {
		if !(len(parts) >= 2 && parts[0] == "api-keys" && parts[1] == "openai-compatibility") {
			return false
		}
	} else if parts[0] != "openai-compatibility" {
		return false
	}
	providerIndex, errProvider := strconv.Atoi(parts[base])
	if errProvider != nil || !allowedProviders[providerIndex] {
		return false
	}
	if parts[base+1] != "models" || parts[base+3] == "" {
		return false
	}
	if _, errModel := strconv.Atoi(parts[base+2]); errModel != nil {
		return false
	}
	field := parts[base+3]
	if !allowed[field] {
		return false
	}
	root := parts[:base+4]
	var cur any = oldMap
	for _, part := range root {
		switch typed := cur.(type) {
		case map[string]any:
			next, ok := typed[part]
			if !ok {
				return false
			}
			cur = next
		case []any:
			idx, errIndex := strconv.Atoi(part)
			if errIndex != nil || idx < 0 || idx >= len(typed) {
				return false
			}
			cur = typed[idx]
		default:
			return false
		}
	}
	if cur == nil {
		return false
	}
	isStrSeq := func(v any) bool {
		seq, ok := v.([]any)
		if !ok {
			return false
		}
		for _, el := range seq {
			if _, isStr := el.(string); !isStr {
				return false
			}
		}
		return true
	}
	switch field {
	case "thinking":
		m, ok := cur.(map[string]any)
		if !ok {
			return true
		}
		levels, has := m["levels"]
		return has && levels != nil && !isStrSeq(levels)
	case "input-modalities", "output-modalities":
		return !isStrSeq(cur)
	}
	return false
}
func compositeAuthorized(oldMap, newMap map[string]any, parts diffPath, allowed map[string]bool, allowedProviders map[int]bool, authBase int, cfg Config) bool {
	if len(parts) < 5 {
		return false
	}
	base := authBase
	if base == 2 {
		if !(len(parts) >= 2 && parts[0] == "api-keys" && parts[1] == "openai-compatibility") {
			return false
		}
	} else if parts[0] != "openai-compatibility" {
		return false
	}
	if base+3 != len(parts)-1 {
		return false
	}
	providerIndex, errProvider := strconv.Atoi(parts[base])
	if errProvider != nil || !allowedProviders[providerIndex] {
		return false
	}
	if parts[base+1] != "models" {
		return false
	}
	if _, errModel := strconv.Atoi(parts[base+2]); errModel != nil {
		return false
	}
	field := parts[base+3]
	if !allowed[field] {
		return false
	}
	nav := func(root map[string]any) (any, bool) {
		var cur any = root
		for _, part := range parts {
			switch typed := cur.(type) {
			case map[string]any:
				next, ok := typed[part]
				if !ok {
					return nil, false
				}
				cur = next
			case []any:
				idx, errIndex := strconv.Atoi(part)
				if errIndex != nil || idx < 0 || idx >= len(typed) {
					return nil, false
				}
				cur = typed[idx]
			default:
				return nil, false
			}
		}
		return cur, true
	}
	oldVal, oldOK := nav(oldMap)
	newVal, newOK := nav(newMap)
	if !newOK {
		return false
	}
	isStrSeq := func(v any) bool {
		seq, ok := v.([]any)
		if !ok {
			return false
		}
		for _, el := range seq {
			if _, isStr := el.(string); !isStr {
				return false
			}
		}
		return true
	}
	switch field {
	case "thinking":
		m, ok := newVal.(map[string]any)
		if !ok || len(m) != 1 {
			return false
		}
		levels, hasLevels := m["levels"]
		if !hasLevels || !isStrSeq(levels) {
			return false
		}
		if oldOK && oldVal != nil {
			// only under explicit
			return cfg.overwrites("thinking")
		}
		return true
	case "input-modalities", "output-modalities":
		if !isStrSeq(newVal) {
			return false
		}
		if !oldOK || oldVal == nil {
			return true
		}
		if isStrSeq(oldVal) {
			return true
		}
		// same repair only then).
		return cfg.overwrites(field)
	}
	return false
}
func compositeShapeOK(newMap map[string]any, parts diffPath) bool {
	nav := func(root map[string]any, ps diffPath) (any, bool) {
		var cur any = root
		for _, part := range ps {
			switch typed := cur.(type) {
			case map[string]any:
				next, ok := typed[part]
				if !ok {
					return nil, false
				}
				cur = next
			case []any:
				idx, errIndex := strconv.Atoi(part)
				if errIndex != nil || idx < 0 || idx >= len(typed) {
					return nil, false
				}
				cur = typed[idx]
			default:
				return nil, false
			}
		}
		return cur, true
	}
	isStrSeq := func(v any) bool {
		seq, ok := v.([]any)
		if !ok {
			return false
		}
		for _, el := range seq {
			if _, isStr := el.(string); !isStr {
				return false
			}
		}
		return true
	}
	for i, seg := range parts {
		switch seg {
		case "thinking":
			rest := parts[i+1:]
			if len(rest) == 0 {
				return true // parent handled by compositeAuthorized
			}
			if rest[0] != "levels" {
				return true
			}
			levelsVal, ok := nav(newMap, parts[:i+2])
			return ok && isStrSeq(levelsVal)
		case "input-modalities", "output-modalities":
			fieldVal, ok := nav(newMap, parts[:i+1])
			return ok && isStrSeq(fieldVal)
		}
	}
	return true
}
func aliasIsName(root map[string]any, parts diffPath) bool {
	var cur any = root
	for _, part := range parts[:len(parts)-1] {
		switch typed := cur.(type) {
		case map[string]any:
			next, ok := typed[part]
			if !ok {
				return false
			}
			cur = next
		case []any:
			idx, errIndex := strconv.Atoi(part)
			if errIndex != nil || idx < 0 || idx >= len(typed) {
				return false
			}
			cur = typed[idx]
		default:
			return false
		}
	}
	model, ok := cur.(map[string]any)
	if !ok {
		return false
	}
	alias, _ := model["alias"].(string)
	name, _ := model["name"].(string)
	return name != "" && alias == name
}
func pathAllowed(parts diffPath, allowed map[string]bool, allowedProviders map[int]bool, authBase int) bool {
	if len(parts) < 5 {
		return false
	}
	base := authBase
	if base == 2 {
		if !(len(parts) >= 2 && parts[0] == "api-keys" && parts[1] == "openai-compatibility") {
			return false
		}
	} else if parts[0] != "openai-compatibility" {
		return false
	}
	if base+3 >= len(parts) {
		return false
	}
	providerIndex, errProvider := strconv.Atoi(parts[base])
	if errProvider != nil || !allowedProviders[providerIndex] {
		return false
	}
	if parts[base+1] != "models" {
		return false
	}
	if _, errModel := strconv.Atoi(parts[base+2]); errModel != nil {
		return false
	}
	field := parts[base+3]
	if !allowed[field] {
		return false
	}
	rest := parts[base+4:]
	switch field {
	case "thinking":
		if len(rest) == 0 {
			return false
		}
		return (len(rest) == 1 && rest[0] == "levels") ||
			(len(rest) == 2 && rest[0] == "levels" && isInteger(rest[1]))
	case "input-modalities", "output-modalities":
		return len(rest) == 1 && isInteger(rest[0])
	}
	if len(rest) == 0 {
		return true
	}
	return false
}
func aliasPresent(provider provRef) bool {
	models := provider.models
	if models == nil {
		return false
	}
	if models.Kind == yaml.AliasNode || models.Anchor != "" {
		return true
	}
	if models.Kind != yaml.SequenceNode {
		return false
	}
	for _, item := range models.Content {
		if item.Kind == yaml.AliasNode || item.Anchor != "" {
			return true
		}
		if item.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(item.Content); i += 2 {
			if item.Content[i+1].Kind == yaml.AliasNode || item.Content[i+1].Anchor != "" {
				return true
			}
		}
	}
	return false
}
func isTruthyState(node *yaml.Node) (bool, bool) {
	node = derefNode(node)
	if node == nil {
		return false, true
	}
	if node.Kind != yaml.ScalarNode {
		return false, false
	}
	if node.Tag == "!!str" && node.Style != 0 {
		return false, false
	}
	if node.Tag != "" && node.Tag != "!!bool" && node.Tag != "!!str" {
		return false, false
	}
	switch node.Value {
	case "true", "True", "TRUE", "yes", "Yes", "YES", "on", "On", "ON", "y", "Y":
		return true, true
	case "false", "False", "FALSE", "no", "No", "NO", "off", "Off", "OFF", "n", "N":
		return false, true
	}
	return false, false
}
func isTruthy(node *yaml.Node) bool {
	v, _ := isTruthyState(node)
	return v
}

type diffPath []string

func (d diffPath) last() string {
	if len(d) == 0 {
		return ""
	}
	return d[len(d)-1]
}
func collectDiff(prefix diffPath, oldVal, newVal any, out *[]diffPath, depth int) {
	if depth > 12 {
		if reflect.DeepEqual(oldVal, newVal) {
			return
		}
		*out = append(*out, diffPath{"<nested>"})
		return
	}
	switch oldTyped := oldVal.(type) {
	case map[string]any:
		newTyped, ok := newVal.(map[string]any)
		if !ok {
			*out = append(*out, prefix)
			return
		}
		keys := make([]string, 0, len(oldTyped)+len(newTyped))
		seen := map[string]bool{}
		for key := range oldTyped {
			keys = append(keys, key)
			seen[key] = true
		}
		for key := range newTyped {
			if !seen[key] {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			oldChild, okOld := oldTyped[key]
			newChild, okNew := newTyped[key]
			child := append(append(diffPath{}, prefix...), key)
			if !okOld || !okNew {
				*out = append(*out, child)
				continue
			}
			collectDiff(child, oldChild, newChild, out, depth+1)
		}
	case []any:
		newTyped, ok := newVal.([]any)
		if !ok || len(newTyped) != len(oldTyped) {
			*out = append(*out, prefix)
			return
		}
		for i := range oldTyped {
			child := append(append(diffPath{}, prefix...), strconv.Itoa(i))
			collectDiff(child, oldTyped[i], newTyped[i], out, depth+1)
		}
	case map[any]any:
		if !reflect.DeepEqual(oldVal, newVal) {
			*out = append(*out, prefix)
		}
	default:
		if !sameScalar(oldVal, newVal) {
			*out = append(*out, prefix)
		}
	}
}
func sameScalar(a, b any) bool {
	switch av := a.(type) {
	case int:
		switch bv := b.(type) {
		case int:
			return av == bv
		case int64:
			return int64(av) == bv
		case uint64:
			return av >= 0 && uint64(av) == bv
		case float64:
			return numericEqual(bv, av)
		}
	case int64:
		switch bv := b.(type) {
		case int:
			return av == int64(bv)
		case int64:
			return av == bv
		case uint64:
			return av >= 0 && uint64(av) == bv
		case float64:
			return numericEqual(bv, av)
		}
	case uint64:
		switch bv := b.(type) {
		case int:
			return bv >= 0 && av == uint64(bv)
		case int64:
			return bv >= 0 && av == uint64(bv)
		case uint64:
			return av == bv
		case float64:
			return numericEqual(bv, av)
		}
	case float64:
		return numericEqual(av, b)
	case string:
		if bv, ok := b.(string); ok {
			return av == bv
		}
	case bool:
		if bv, ok := b.(bool); ok {
			return av == bv
		}
	case time.Time:
		if bv, ok := b.(time.Time); ok {
			return av.Equal(bv)
		}
	case []byte:
		if bv, ok := b.([]byte); ok {
			return bytes.Equal(av, bv)
		}
	case nil:
		return b == nil
	}
	return false
}
func numericEqual(f float64, b any) bool {
	ratF, okF := ratOfFloat(f)
	if !okF {
		// Inf/NaN: equal only to an
		bf, isFloat := b.(float64)
		return isFloat && f == bf
	}
	switch bv := b.(type) {
	case float64:
		ratB, okB := ratOfFloat(bv)
		return okB && ratF.Cmp(ratB) == 0
	case int:
		return ratF.Cmp(new(big.Rat).SetInt64(int64(bv))) == 0
	case int64:
		return ratF.Cmp(new(big.Rat).SetInt64(bv)) == 0
	case uint64:
		return ratF.Cmp(new(big.Rat).SetUint64(bv)) == 0
	}
	return false
}
func ratOfFloat(f float64) (*big.Rat, bool) {
	r := new(big.Rat).SetFloat64(f)
	return r, r != nil
}

// In-place (NOT rename-atomic) write, process-LOCAL scope only: the
// check-to-truncate race (an external writer slipping between the
// hash check and truncate on the SAME inode) and a torn live file
// if the process crashes remain. Pathname replacement is bound by
// snapshot identity + post-write SameFile verification.
func writeAt(ctx context.Context, cfg Config, doc *cfgDoc, newRaw []byte) (string, error) {
	if errCtx := ctx.Err(); errCtx != nil {
		return "", errCtx
	}
	// Snapshot handle: bytes + strong identity from the SAME open.
	snapHandle, errSnapOpen := openNoBlockRead(cfg.ConfigPath)
	if errSnapOpen != nil {
		return "", fmt.Errorf("%w: %w", errWriteReread, errSnapOpen)
	}
	snapInfo, errSnapStat := snapHandle.Stat()
	var current []byte
	var errRead error
	snapID := ""
	if errSnapStat == nil && snapInfo.Mode().IsRegular() {
		snapID = fileIDHandle(snapHandle)
		current, errRead = io.ReadAll(snapHandle)
	} else if errSnapStat != nil {
		errRead = errSnapStat
	} else {
		errRead = errors.New("config path is not a regular file")
	}
	_ = snapHandle.Close()
	if errRead != nil {
		return "", fmt.Errorf("%w: %w", errWriteReread, errRead)
	}
	if doc.id == "" || snapID == "" || snapID != doc.id {
		return "", errWriteConflict
	}
	sum := sha256.Sum256(current)
	if hex.EncodeToString(sum[:]) != doc.hash {
		return "", errWriteConflict
	}
	backup := bakName(cfg.ConfigPath, time.Now().Format("20060102-150405.000000"))
	var bakID os.FileInfo
	bakIdentitySink = func(i os.FileInfo) { bakID = i }
	defer func() { bakIdentitySink = nil }()
	for {
		if errCopy := writeBak(backup, current, doc.mode); errCopy != nil {
			if errors.Is(errCopy, os.ErrExist) {
				backup += "-1"
				continue
			}
			return "", fmt.Errorf("%w: %w", errWriteBackup, errCopy)
		}
		break
	}
	invokeHook("post-backup")
	if errCtx := ctx.Err(); errCtx != nil {
		return backup, errCtx
	}
	if errDir := syncDirChecked(filepath.Dir(cfg.ConfigPath)); errDir != nil {
		return backup, fmt.Errorf("%w: %w", errWriteDirSync, errDir)
	}
	dir := filepath.Dir(cfg.ConfigPath)
	staged, errTemp := createPrivateTemp(dir)
	if errTemp != nil {
		return backup, fmt.Errorf("%w: %w", errWriteStaging, errTemp)
	}
	stagedName := staged.Name()
	stagedInfo, _ := staged.Stat()
	defer func() {
		// Identity-checked cleanup
		if lstNow, errNow := os.Lstat(stagedName); errNow == nil && lstNow.Mode().IsRegular() && stagedInfo != nil && os.SameFile(stagedInfo, lstNow) {
			_ = os.Remove(stagedName)
		}
	}()
	if _, errWrite := staged.Write(newRaw); errWrite != nil {
		_ = staged.Close()
		return backup, fmt.Errorf("%w: %w", errWriteStaging, errWrite)
	}
	if errSync := staged.Sync(); errSync != nil {
		_ = staged.Close()
		return backup, fmt.Errorf("%w: %w", errWriteStaging, errSync)
	}
	if errClose := staged.Close(); errClose != nil {
		return backup, fmt.Errorf("%w: %w", errWriteStaging, errClose)
	}
	invokeHook("post-staging")
	if errCtx := ctx.Err(); errCtx != nil {
		return backup, errCtx
	}
	if afterStage != nil {
		afterStage()
	}
	liveNow, errReread := readRegularFile(cfg.ConfigPath)
	if errReread != nil {
		return backup, fmt.Errorf("%w: %w", errWriteReread, errReread)
	}
	liveSum := sha256.Sum256(liveNow)
	if hex.EncodeToString(liveSum[:]) != doc.hash {
		return backup, errWriteConflict
	}
	invokeHook("post-final-hash")
	if errCtx := ctx.Err(); errCtx != nil {
		return backup, errCtx
	}
	// Published backup must STILL hold the original bytes right
	// before mutation: a backup removed/replaced during staging
	// would leave the reported recovery path lying.
	if errBak := verifyPublishedBackup(backup, current); errBak != nil {
		// Pathname cannot be proved: never claim a retained backup.
		return "", fmt.Errorf("%w: %w", errWriteBackup, errBak)
	}
	// Identity carried into the final guard: an open handle on the
	// verified backup stays live through truncation.
	bakGuard, errGuard := openNoBlockRead(backup)
	if errGuard != nil {
		return "", fmt.Errorf("%w: %w", errWriteBackup, errGuard)
	}
	defer bakGuard.Close()
	if gst, errG := bakGuard.Stat(); errG != nil {
		return "", fmt.Errorf("%w: %w", errWriteBackup, errG)
	} else if lstG, errL := os.Lstat(backup); errL != nil || !lstG.Mode().IsRegular() || !os.SameFile(gst, lstG) {
		return "", fmt.Errorf("%w: backup identity changed", errWriteBackup)
	}
	// Handle-verified write: identity+content verified on the same
	// open handle that is truncated (stubbed seam keeps old flow).
	var resInPlace writeResult
	var errInPlace error
	if stubbedIP && stubIP != nil {
		resInPlace, errInPlace = writeIP2(cfg.ConfigPath, newRaw, doc.mode)
	} else {
		resInPlace, errInPlace = writeVerifiedInPlace(ctx, cfg.ConfigPath, doc.hash, doc.id, newRaw, doc.mode, backup, bakGuard, bakID)
	}
	if errInPlace != nil {
		// Pathname changed after a completed write: retain backup,
		// never restore through the changed pathname, keep outcome.
		if errors.Is(errInPlace, errWritePathChanged) {
			return backup, fmt.Errorf("%w (backup retained)", errWritePathChanged)
		}
		// The backup itself could not be proved: do not claim it.
		if errors.Is(errInPlace, errWriteBackupGone) {
			return "", fmt.Errorf("%w", errWriteBackup)
		}
		// Definite pre-mutation outcomes keep their type: no
		// truncation was attempted, so no recovery is needed.
		if errors.Is(errInPlace, errWriteConflict) || errors.Is(errInPlace, errWriteReread) ||
			errors.Is(errInPlace, context.Canceled) || errors.Is(errInPlace, context.DeadlineExceeded) {
			if !resInPlace.truncated {
				return backup, fmt.Errorf("%w (backup retained)", errInPlace)
			}
			return backup, fmt.Errorf("%w: %w (backup retained)", errWriteUnprovenPost, errInPlace)
		}
		// Ownership: restore only a
		if !settledOwned(resInPlace, cfg.ConfigPath, newRaw) {
			if !resInPlace.truncated {
				return backup, fmt.Errorf("%w (backup retained)", errWriteUnproven)
			}
			return backup, fmt.Errorf("%w (backup retained)", errWriteUnprovenPost)
		}
		if errRestore := restoreIP(cfg.ConfigPath, current, doc.mode, resInPlace); errRestore != nil {
			if errors.Is(errRestore, errWriteRestoreUnverified) {
				return backup, fmt.Errorf("%w (backup retained)", errWriteRestoreUnverified)
			}
			return backup, fmt.Errorf("%w: %w (backup retained)", errWriteRestoreFailed, errRestore)
		}
		return backup, fmt.Errorf("%w", errWriteRestored)
	}
	invokeHook("post-write")
	// Success is only claimed after the live pathname is proven to
	// hold exactly the bytes we wrote on the SAME identity, with the
	// pathname re-bound after the read: a same-inode edit or a
	// replacement during the write must never be reported as
	// Written with history.
	if verH, errVerOpen := openNoBlockRead(cfg.ConfigPath); errVerOpen != nil {
		return backup, fmt.Errorf("%w: %w", errWriteUnverifiedContent, errVerOpen)
	} else {
		verSt, errVerStat := verH.Stat()
		verBytes := make([]byte, len(newRaw)+1)
		nVer, errVerRead := verH.ReadAt(verBytes, 0)
		verID := fileIDHandle(verH)
		_ = verH.Close()
		postHook()
		lstPost, errPost := os.Lstat(cfg.ConfigPath)
		if errVerStat != nil || !verSt.Mode().IsRegular() || nVer != len(newRaw) || (errVerRead != nil && errVerRead != io.EOF) || !bytes.Equal(verBytes[:len(newRaw)], newRaw) {
			return backup, errWriteUnverifiedContent
		}
		if resInPlace.info != nil && !os.SameFile(resInPlace.info, verSt) {
			return backup, errWriteUnverifiedContent
		}
		if resInPlace.id != "" && verID != resInPlace.id {
			return backup, errWriteUnverifiedContent
		}
		if errPost != nil || !lstPost.Mode().IsRegular() || !os.SameFile(verSt, lstPost) {
			return backup, errWriteUnverifiedContent
		}
	}
	if dirFile, errOpen := openNoBlockRead(dir); errOpen == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	pruneProt(cfg.ConfigPath, cfg.BackupKeep, backup)
	return backup, nil
}

var afterStage func()
var befGuard func(stage string)
var afterFetch func()
var befWrite func()
var postHook = func() {}

func invokeHook(stage string) {
	if befGuard != nil {
		befGuard(stage)
	}
}

var writeBak = func(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	handle, errTemp := createPrivateTemp(dir)
	if errTemp != nil {
		return errTemp
	}
	tmpName := handle.Name()
	// Creation identity captured
	createdInfo, errInfo0 := handle.Stat()
	removeTmpChecked := func() {
		if createdInfo == nil {
			return
		}
		// Lstat (non-following): a
		if lstNow, errNow := os.Lstat(tmpName); errNow == nil && lstNow.Mode().IsRegular() && os.SameFile(createdInfo, lstNow) {
			_ = os.Remove(tmpName)
		}
	}
	if errInfo0 != nil {
		_ = handle.Close()
		removeTmpChecked()
		return errInfo0
	}
	fail := func(err error) error {
		_ = handle.Close()
		removeTmpChecked()
		return err
	}
	if _, errWrite := handle.Write(data); errWrite != nil {
		return fail(errWrite)
	}
	if errSync := bakSync(handle); errSync != nil {
		return fail(errSync)
	}
	info, errInfo := handle.Stat()
	if errInfo != nil {
		return fail(errInfo)
	}
	if errClose := bakClose(handle); errClose != nil {
		removeTmpChecked()
		return errClose
	}
	if lstSrc, errSrc := os.Lstat(tmpName); errSrc != nil || !lstSrc.Mode().IsRegular() || !os.SameFile(info, lstSrc) {
		return fmt.Errorf("backup source identity verification failed")
	}
	if errLink := os.Link(tmpName, path); errLink != nil {
		removeTmpChecked()
		return errLink
	}
	removeTmpChecked()
	verify, errOpenV := openNoBlockRead(path)
	if errOpenV != nil {
		// Open failure: pathname
		return errOpenV
	}
	lstPub, errLst := os.Lstat(path)
	if errLst != nil || !lstPub.Mode().IsRegular() || !os.SameFile(createdInfo, lstPub) {
		_ = verify.Close()
		return fmt.Errorf("backup identity verification failed")
	}
	vinfo, errStatV := verify.Stat()
	same := errStatV == nil && os.SameFile(info, vinfo)
	var live []byte
	var errReadV error
	if same {
		live, errReadV = io.ReadAll(verify)
	}
	_ = verify.Close()
	if !same {
		return fmt.Errorf("backup identity verification failed")
	}
	if errReadV != nil || !bytes.Equal(live, data) {
		// Proven ours (SameFile held
		if lstNow, errNow := os.Lstat(path); errNow == nil && lstNow.Mode().IsRegular() && os.SameFile(info, lstNow) {
			_ = os.Remove(path)
		}
		return fmt.Errorf("backup contents verification failed")
	}
	if dh, errDirOpen := openNoBlockRead(dir); errDirOpen == nil {
		_ = dh.Sync()
		_ = dh.Close()
	}
	if bakIdentitySink != nil {
		bakIdentitySink(createdInfo)
	}
	return nil
}
var bakSync = func(f *os.File) error { return f.Sync() }

// bakIdentitySink receives the privately created backup's identity at
// publication; writeAt carries it into the truncation guard.
var bakIdentitySink func(os.FileInfo)

// liveRecheckFn is the pre-truncation live snapshot reread (test seam).
var liveRecheckFn = func(f *os.File, buf []byte) (int, error) {
	return io.ReadFull(io.NewSectionReader(f, 0, int64(len(buf))), buf)
}

// bakGuardReadFn is the bounded exact-byte read of the carried backup
// handle at the mutation boundary (test seam for interleavings).
var bakGuardReadFn = func(f *os.File, want int64) ([]byte, error) {
	buf := make([]byte, want+1)
	n, err := io.ReadFull(f, buf)
	if err == io.ErrUnexpectedEOF || err == io.EOF {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if int64(n) != want {
		return nil, errors.New("backup handle holds unexpected length")
	}
	return buf[:n], nil
}

// verifyPublishedBackup re-establishes, immediately before the live
// mutation, that the published backup is a regular file holding the
// expected original bytes.
func verifyPublishedBackup(path string, expected []byte) error {
	h, errOpen := openNoBlockRead(path)
	if errOpen != nil {
		return errOpen
	}
	defer h.Close()
	st, errStat := h.Stat()
	if errStat != nil || !st.Mode().IsRegular() {
		return errors.New("published backup is not a regular file")
	}
	data, errRead := io.ReadAll(h)
	if errRead != nil {
		return errRead
	}
	if !bytes.Equal(data, expected) {
		return errors.New("published backup contents changed")
	}
	return nil
}

var bakClose = func(f *os.File) error { return f.Close() }
var dirOpenFn = func(dir string) (*os.File, error) { return openNoBlockRead(dir) }
var dirSync = func(f *os.File) error { return f.Sync() }
var dirCloseFn = func(f *os.File) error { return f.Close() }

func syncDirChecked(dir string) error {
	handle, errOpen := dirOpenFn(dir)
	if errOpen != nil {
		return errOpen
	}
	if info, errStat := handle.Stat(); errStat != nil || !info.IsDir() {
		_ = dirCloseFn(handle)
		if errStat != nil {
			return errStat
		}
		return errors.New("sync target is not a directory")
	}
	if errSync := dirSync(handle); errSync != nil {
		if errClose := dirCloseFn(handle); errClose != nil {
			return errClose
		}
		if dirSyncBad(errSync) {
			return nil
		}
		return errSync
	}
	return dirCloseFn(handle)
}
func dirSyncBad(err error) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && uint64(errno) == 5 {
		return true
	}
	return false
}

type writeResult struct {
	opened    bool
	truncated bool
	wrote     int64
	// id is the file identity
	id   string
	info os.FileInfo
	// prefix is the exact
	prefix []byte
}

func settledOwned(res writeResult, path string, newRaw []byte) bool {
	if !res.opened || !res.truncated || res.id == "" || res.info == nil ||
		res.wrote < 0 || res.wrote > int64(len(newRaw)) {
		return false
	}
	st, errStat := os.Stat(path)
	if errStat != nil || !os.SameFile(res.info, st) {
		return false
	}
	curID := strongID(path, st)
	if curID != res.id {
		return false
	}
	live, errLive := readRegularFile(path)
	return errLive == nil && int64(len(live)) == res.wrote && bytes.Equal(live, newRaw[:res.wrote])
}

var restoreIP = restoreOwned
var restoreCloseFn = func(f *os.File) error { return f.Close() }

// restorePreReadFn runs after the writable-handle snapshot and before
// the exact-content read; restoreVerifyHook runs after verification
// and before the final pathname recheck (test seams).
var restorePreReadFn = func() {}
var restoreVerifyHook = func() {}

// restoreReadAt is the writable-handle read used to prove the exact
// partial-write state; a test can inject an error after the prefix.
var restoreReadAt = func(f *os.File, b []byte, off int64) (int, error) { return f.ReadAt(b, off) }

// restoreFinalReadFn is the last read of the reopened live pathname
// (test seam for a replacement during that read).
var restoreFinalReadFn = func(f *os.File, b []byte) (int, error) { return f.ReadAt(b, 0) }

// readAllHandleFn is the final verified-handle read; a failure here
// happens BEFORE any truncation and is typed errWriteReread.
var readAllHandleFn = func(f *os.File) ([]byte, error) { return io.ReadAll(f) }

func restoreOwned(path string, orig []byte, mode os.FileMode, res writeResult) error {
	handle, errOpen := openNoBlockReadWrite(path, mode)
	if errOpen != nil {
		return errOpen
	}
	restoreErr := func() error {
		st, errStat := handle.Stat()
		if errStat != nil || !st.Mode().IsRegular() || res.info == nil || !os.SameFile(res.info, st) {
			return errors.New("live file identity changed before restore")
		}
		curID := fileIDHandle(handle)
		if curID == "" || res.id == "" || curID != res.id {
			return errors.New("live file identity unproven before restore")
		}
		if st.Size() != res.wrote {
			return errors.New("live file length changed before restore")
		}
		restorePreReadFn()
		// Exact length+bytes on the WRITABLE handle: a bounded
		// read of wrote+1 detects any trailing data appended to
		// the same inode after the size snapshot, and a non-EOF
		// read error is never treated as proof of EOF.
		live := make([]byte, res.wrote)
		nLive := 0
		for int64(nLive) < res.wrote {
			n, errR := restoreReadAt(handle, live[nLive:], int64(nLive))
			nLive += n
			if errR != nil {
				if errR == io.EOF && int64(nLive) == res.wrote {
					break
				}
				return errR
			}
		}
		if !bytes.Equal(live, res.prefix) {
			return errors.New("live file content changed before restore")
		}
		var extra [1]byte
		eofProven := false
		for tries := 0; tries < 3; tries++ {
			n, errR := restoreReadAt(handle, extra[:], res.wrote)
			if n > 0 {
				return errors.New("live file has trailing data before restore")
			}
			if errR == io.EOF {
				eofProven = true
				break
			}
			if errR != nil {
				return errR
			}
		}
		if !eofProven {
			return errors.New("live file EOF unproven before restore")
		}
		if _, errSeek := handle.Seek(0, 0); errSeek != nil {
			return errSeek
		}
		if _, errWrite := handle.Write(orig); errWrite != nil {
			return errWrite
		}
		if errTrunc := handle.Truncate(int64(len(orig))); errTrunc != nil {
			return errTrunc
		}
		return handle.Sync()
	}()
	closeErr := restoreCloseFn(handle)
	if restoreErr != nil && closeErr != nil {
		return errors.Join(restoreErr, closeErr)
	}
	if restoreErr != nil {
		return restoreErr
	}
	if closeErr != nil {
		return closeErr
	}
	// Live-path re-verification after restoration: the configured
	// pathname must still name the restored file with the original
	// content, or restoration of the LIVE config is unverified.
	verify, errVerifyOpen := openNoBlockRead(path)
	if errVerifyOpen != nil {
		return fmt.Errorf("%w: %w", errWriteRestoreUnverified, errVerifyOpen)
	}
	defer verify.Close()
	vst, errVStat := verify.Stat()
	if errVStat != nil || !vst.Mode().IsRegular() || !os.SameFile(res.info, vst) {
		return errWriteRestoreUnverified
	}
	if vid := fileIDHandle(verify); vid == "" || res.id == "" || vid != res.id {
		return errWriteRestoreUnverified
	}
	restored := make([]byte, len(orig)+1)
	nRestored, errVRead := verify.ReadAt(restored, 0)
	if errVRead != nil && errVRead != io.EOF {
		return fmt.Errorf("%w: %w", errWriteRestoreUnverified, errVRead)
	}
	if !bytes.Equal(restored[:len(orig)], orig) {
		return errWriteRestoreUnverified
	}
	// A same-identity file with the original bytes followed by EXTRA
	// bytes is not restored: exact length required.
	if vst.Size() != int64(len(orig)) || nRestored != len(orig) {
		return errWriteRestoreUnverified
	}
	// Final pathname recheck: the configured name must STILL name
	// the file we just verified (a replacement during verification
	// would otherwise be reported as a live restore).
	restoreVerifyHook()
	final, errFinalOpen := openNoBlockRead(path)
	if errFinalOpen != nil {
		return fmt.Errorf("%w: %w", errWriteRestoreUnverified, errFinalOpen)
	}
	defer final.Close()
	fst, errFStat := final.Stat()
	if errFStat != nil || !os.SameFile(vst, fst) || fileIDHandle(final) != res.id {
		return errWriteRestoreUnverified
	}
	// Same-inode appends after content verification must not be
	// reported as a successful restore: revalidate size+contents.
	if fst.Size() != int64(len(orig)) {
		return errWriteRestoreUnverified
	}
	finalBytes := make([]byte, len(orig)+1)
	nFinal, errFRead := restoreFinalReadFn(final, finalBytes)
	if (errFRead != nil && errFRead != io.EOF) || nFinal != len(orig) {
		return errWriteRestoreUnverified
	}
	// Re-stat AFTER the read: a same-inode append between EOF and
	// here must not pass as restored.
	if fstAfter, errAfter := final.Stat(); errAfter != nil || fstAfter.Size() != int64(len(orig)) {
		return errWriteRestoreUnverified
	}
	if !bytes.Equal(finalBytes[:len(orig)], orig) {
		return errWriteRestoreUnverified
	}
	// Pathname recheck AFTER the final read: a replacement during the
	// read must not be reported as a live restore.
	post, errPostOpen := openNoBlockRead(path)
	if errPostOpen != nil {
		return fmt.Errorf("%w: %w", errWriteRestoreUnverified, errPostOpen)
	}
	defer post.Close()
	pst, errPst := post.Stat()
	if errPst != nil || !os.SameFile(vst, pst) || fileIDHandle(post) != res.id {
		return errWriteRestoreUnverified
	}
	return nil
}

func strongID(path string, st os.FileInfo) string {
	if handle, errOpen := openNoBlockRead(path); errOpen == nil {
		defer handle.Close()
		if info, errStat := handle.Stat(); errStat != nil || !info.Mode().IsRegular() {
			return ""
		}
		return fileIDHandle(handle)
	}
	return ""
}

// writeVerifiedInPlace opens the target once, verifies identity
// and expected content on that handle, then truncates+writes it.
func writeVerifiedInPlace(ctx context.Context, path string, expectedHash string, expectedID string, data []byte, mode os.FileMode, backupPath string, backupGuard *os.File, backupID os.FileInfo) (writeResult, error) {
	var res writeResult
	if lst, errLst := os.Lstat(path); errLst == nil && lst.Mode()&os.ModeSymlink != 0 {
		return res, errors.New("write target is a symlink; refusing")
	}
	handle, errOpen := openNoBlockReadWrite(path, mode)
	if errOpen != nil {
		return res, errOpen
	}
	res.opened = true
	st, errStat := handle.Stat()
	if errStat != nil {
		_ = handle.Close()
		return res, errStat
	}
	if !st.Mode().IsRegular() {
		_ = handle.Close()
		res.opened = false
		return res, errors.New("write target is not a regular file")
	}
	res.id = fileIDHandle(handle)
	res.info = st
	if expectedID == "" || res.id == "" || res.id != expectedID {
		_ = handle.Close()
		res.opened = false
		return res, errWriteConflict
	}
	current, errRead := readAllHandleFn(handle)
	if errRead != nil {
		_ = handle.Close()
		return res, fmt.Errorf("%w: %w", errWriteReread, errRead)
	}
	sum := sha256.Sum256(current)
	if hex.EncodeToString(sum[:]) != expectedHash {
		_ = handle.Close()
		res.opened = false
		return res, errWriteConflict
	}
	if ctx != nil {
		if errCtx := ctx.Err(); errCtx != nil {
			_ = handle.Close()
			res.opened = false
			return res, errCtx
		}
	}
	// The backup read below is file-sized I/O, so the live snapshot
	// is revalidated AFTER it, immediately before truncating: a newer
	// save to this inode during that read is never overwritten
	// (length AND content, so an append is caught too).
	// FINAL guard, immediately before truncation: the published
	// backup must still be the file we verified (same identity on
	// its carried handle) and still hold the original bytes. The
	// pathname is revalidated AGAIN after the read, against the
	// held identity, at the mutation boundary.
	if backupGuard != nil {
		gst, errG := backupGuard.Stat()
		lstG, errL := os.Lstat(backupPath)
		if errG != nil || errL != nil || !lstG.Mode().IsRegular() || !os.SameFile(gst, lstG) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		// The held backup must be the privately created file and
		// must NOT be the live inode: truncating a hard-linked
		// "backup" would destroy the only recovery copy.
		if backupID != nil && !os.SameFile(backupID, gst) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		if os.SameFile(gst, st) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		if gst.Size() != int64(len(current)) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		bakBytes, errB := bakGuardReadFn(backupGuard, int64(len(current)))
		if errB != nil || !bytes.Equal(bakBytes, current) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		if _, errSeekB := backupGuard.Seek(0, io.SeekStart); errSeekB != nil {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		// Pathname must STILL name the held identity after the read.
		lstPost, errPost := os.Lstat(backupPath)
		if errPost != nil || !lstPost.Mode().IsRegular() || !os.SameFile(gst, lstPost) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		if ctx != nil {
			if errCtx := ctx.Err(); errCtx != nil {
				_ = handle.Close()
				res.opened = false
				return res, errCtx
			}
		}
	}
	// The backup read is file-sized I/O: revalidate the live snapshot
	// AFTER it, then re-prove the carried backup immediately before
	// truncation, then observe cancellation, then mutate.
	recheck := make([]byte, len(current)+1)
	nRecheck, errRe := liveRecheckFn(handle, recheck)
	if errRe != nil && errRe != io.ErrUnexpectedEOF && errRe != io.EOF {
		_ = handle.Close()
		res.opened = false
		return res, errWriteConflict
	}
	if nRecheck != len(current) {
		_ = handle.Close()
		res.opened = false
		return res, errWriteConflict
	}
	reSum := sha256.Sum256(recheck[:nRecheck])
	if hex.EncodeToString(reSum[:]) != expectedHash {
		_ = handle.Close()
		res.opened = false
		return res, errWriteConflict
	}
	if backupGuard != nil {
		// Pathname and content are re-proven at the mutation
		// boundary: the held handle alone does not keep the
		// published name bound to that file.
		gst2, errG2 := backupGuard.Stat()
		lst2, errL2 := os.Lstat(backupPath)
		if errG2 != nil || errL2 != nil || !lst2.Mode().IsRegular() || !os.SameFile(gst2, lst2) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		if _, errSeek := backupGuard.Seek(0, io.SeekStart); errSeek != nil {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		reBak, errRB := bakGuardReadFn(backupGuard, int64(len(current)))
		if errRB != nil || !bytes.Equal(reBak, current) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
		// Pathname must STILL name the held backup identity after
		// that read, and must still differ from the live inode.
		lst3, errL3 := os.Lstat(backupPath)
		if errL3 != nil || !lst3.Mode().IsRegular() || !os.SameFile(gst2, lst3) || os.SameFile(gst2, st) {
			_ = handle.Close()
			res.opened = false
			return res, errWriteBackupGone
		}
	}
	if ctx != nil {
		if errCtxFinal := ctx.Err(); errCtxFinal != nil {
			_ = handle.Close()
			res.opened = false
			return res, errCtxFinal
		}
	}
	if errTrunc := handle.Truncate(0); errTrunc != nil {
		_ = handle.Close()
		return res, errTrunc
	}
	res.truncated = true
	if _, errSeek := handle.Seek(0, io.SeekStart); errSeek != nil {
		_ = handle.Close()
		return res, errSeek
	}
	n, errWrite := handle.Write(data)
	res.wrote = int64(n)
	if n > 0 {
		res.prefix = append([]byte(nil), data[:n]...)
	}
	if errWrite != nil {
		_ = handle.Close()
		return res, errWrite
	}
	if errSync := handle.Sync(); errSync != nil {
		_ = handle.Close()
		return res, errSync
	}
	if errClose := handle.Close(); errClose != nil {
		return res, errClose
	}
	// Pathname must still name the written file (replacement after
	// open would leave us writing a detached inode). Write-phase
	// facts are retained on this failure (distinct outcome).
	lstNow, errLst := os.Lstat(path)
	if errLst != nil || !os.SameFile(st, lstNow) {
		return res, errWritePathChanged
	}
	return res, nil
}

func writeIPReal(path string, data []byte, mode os.FileMode) (writeResult, error) {
	var res writeResult
	handle, errOpen := openNoBlockWrite(path, mode)
	if errOpen != nil {
		return res, errOpen
	}
	res.opened = true
	st, errStat := handle.Stat()
	if errStat != nil {
		_ = handle.Close()
		return res, errStat
	}
	if !st.Mode().IsRegular() {
		_ = handle.Close()
		res.opened = false
		return res, errors.New("write target is not a regular file")
	}
	res.id = fileIDHandle(handle)
	res.info = st
	if errTrunc := handle.Truncate(0); errTrunc != nil {
		_ = handle.Close()
		return res, errTrunc
	}
	res.truncated = true
	n, errWrite := handle.Write(data)
	res.wrote = int64(n)
	if n > 0 {
		res.prefix = append([]byte(nil), data[:n]...)
	}
	if errWrite != nil {
		_ = handle.Close()
		return res, errWrite
	}
	if errSync := handle.Sync(); errSync != nil {
		_ = handle.Close()
		return res, errSync
	}
	return res, handle.Close()
}
func writeIP2(path string, data []byte, mode os.FileMode) (writeResult, error) {
	if stubbedIP && stubIP != nil {
		err := stubIP(path, data, mode)
		// is a failure: never trust
		if err == nil && stubResult.truncated && stubResult.wrote < int64(len(data)) {
			err = errWriteUnprovenPost
		}
		return stubResult, err
	}
	return writeIPReal(path, data, mode)
}

var writeIP = func(path string, data []byte, mode os.FileMode) error {
	_, err := writeIPReal(path, data, mode)
	return err
}
var stubIP func(string, []byte, os.FileMode) error
var stubbedIP bool
var stubResult = writeResult{opened: true, truncated: true}

func stubWriteIP(fn func(string, []byte, os.FileMode) error) func() {
	return stubWriteIPResult(fn, writeResult{opened: true, truncated: true})
}

// stubWriteIPResult installs a stub with an explicit result value.
func stubWriteIPResult(fn func(string, []byte, os.FileMode) error, result writeResult) func() {
	prev := writeIP
	writeIP = fn
	stubIP = fn
	stubbedIP = true
	stubResult = result
	return func() {
		writeIP = prev
		stubIP = nil
		stubbedIP = false
		stubResult = writeResult{opened: true, truncated: true}
	}
}
func pruneBackups(configPath string, keep int) { pruneProt(configPath, keep, "") }
func pruneProt(configPath string, keep int, current string) {
	dir := filepath.Dir(configPath)
	entries, errRead := os.ReadDir(dir)
	if errRead != nil {
		return
	}
	base := filepath.Base(configPath)
	// Only the contracted
	prefixes := []string{base + bakPref}
	type cand struct {
		name string
		when time.Time
		id   string
	}
	matches := []cand{}
	currentBase := ""
	if current != "" {
		currentBase = filepath.Base(filepath.Clean(current))
	}
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() {
			// Regular files only:
			continue
		}
		name := entry.Name()
		var suffix string
		for _, pf := range prefixes {
			if strings.HasPrefix(name, pf) {
				suffix = strings.TrimPrefix(name, pf)
				break
			}
		}
		if suffix == "" {
			continue
		}
		when, ok := parseSuffix(suffix)
		if !ok {
			continue
		}
		// Capture STRONG identity
		candPath := filepath.Join(dir, name)
		lst, errLst := os.Lstat(candPath)
		if errLst != nil || !lst.Mode().IsRegular() {
			continue
		}
		handle, errOpen := openNoBlockRead(candPath)
		if errOpen != nil {
			continue
		}
		hinfo, errHStat := handle.Stat()
		if errHStat != nil || !hinfo.Mode().IsRegular() || !os.SameFile(lst, hinfo) {
			_ = handle.Close()
			continue
		}
		candID := fileIDHandle(handle)
		_ = handle.Close()
		if candID == "" {
			continue
		}
		matches = append(matches, cand{name, when, candID})
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].when.Equal(matches[j].when) {
			return matches[i].name < matches[j].name
		}
		return matches[i].when.Before(matches[j].when)
	})
	for _, c := range matches[:max(0, len(matches)-keep)] {
		if currentBase != "" && c.name == currentBase {
			continue
		}
		candPath := filepath.Join(dir, c.name)
		lstNow, errNow := os.Lstat(candPath)
		if errNow != nil || !lstNow.Mode().IsRegular() || c.id == "" {
			continue
		}
		handle, errOpen := openNoBlockRead(candPath)
		if errOpen != nil {
			continue
		}
		hinfo, errHStat := handle.Stat()
		if errHStat != nil || !hinfo.Mode().IsRegular() || !os.SameFile(lstNow, hinfo) {
			_ = handle.Close()
			continue
		}
		nowID := fileIDHandle(handle)
		_ = handle.Close()
		if nowID == "" || nowID != c.id {
			continue
		}
		_ = os.Remove(candPath)
	}
}

const bakPref = ".bak-modeltransparency-"
const bakPrefLegacy = ".bak-modeltrans" + "-"
const stagePref = ".config-modeltransparency-"

func bakName(configPath, suffix string) string {
	return configPath + bakPref + suffix
}
func parseSuffix(suffix string) (time.Time, bool) {
	base := suffix
	for strings.HasSuffix(base, "-1") {
		base = strings.TrimSuffix(base, "-1")
	}
	isDigit := func(s string) bool {
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return len(s) > 0
	}
	shape := func(s string) bool {
		return len(s) == 15 && s[8] == '-' && isDigit(s[:8]) && isDigit(s[9:])
	}
	if strings.Contains(base, ".") {
		head, frac, _ := strings.Cut(base, ".")
		if !shape(head) || len(frac) != 6 || !isDigit(frac) {
			return time.Time{}, false
		}
	} else if !shape(base) {
		return time.Time{}, false
	}
	layout := "20060102-150405"
	if strings.Contains(base, ".") {
		layout = "20060102-150405.000000"
	}
	when, errParse := time.Parse(layout, base)
	if errParse != nil {
		return time.Time{}, false
	}
	return when, true
}
func isInteger(raw string) bool {
	if raw == "" {
		return false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
