package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Plugin-local quota configuration. Reads the CPA config file and the
// standard auth directory locally, in this process only. No key is added,
// copied out, logged, or serialized; no environment secrets are consulted,
// and nothing is written.
//
// config.ParseConfigBytes was verified read-only for this use: it parses
// in memory and applies in-memory normalizations (including bcrypt hashing
// of the management secret in memory and ResolvePluginsDir path expansion).
// It performs no file writes. Size bounds are still enforced here before
// parsing, and the parsed result is reduced immediately to the minimal
// fields this plugin needs; the full parsed config is discarded.

const (
	quotaMaxConfigBytes    = 4 * 1024 * 1024
	quotaMaxAuthFileBytes  = 1 * 1024 * 1024
	quotaMaxAuthDirEntries = 4096
	quotaMaxClientKeys     = 1024
	quotaMaxGoatKeys       = 1024
	quotaMaxKeyBytes       = 1024
)

const (
	quotaGoatConfigBaseURL = "https://api.commandcode.ai/provider/v1"
	quotaDefaultAuthDirGem = "~/.cli-proxy-api"
)

// quotaGoatCredential is one enabled static CommandCode (GOAT) credential
// selected from the config. The key never leaves this process.
type quotaGoatCredential struct {
	index    string
	apiKey   string
	proxyURL string
}

// quotaCodexCredential is one enabled Codex OAuth record read from the
// standard auth directory. Metadata is the decoded auth JSON (bounded).
type quotaCodexCredential struct {
	index    string
	metadata map[string]any
	proxyURL string
}

// quotaConfig is the minimal plugin-local snapshot derived from the CPA
// config file plus the standard auth directory.
//
// clientKeys holds the existing static CPA API keys (access.api-keys),
// hashed only for constant-time comparison; plaintext is never retained.
type quotaConfig struct {
	loopback   bool
	clientKeys map[[32]byte]struct{}
	goat       []quotaGoatCredential
	codex      []quotaCodexCredential
	authDir    string
}

// quotaLoopbackHost reports whether an explicit bind host is loopback.
// Empty means "all interfaces" in CPA and is NOT loopback here: the bind
// must be explicit. "localhost" and loopback IPs (v4/v6) qualify.
func quotaLoopbackHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// allowsClientKey reports whether key exactly matches one of the existing
// static CPA API keys. Comparison is constant-time over SHA-256 digests so
// no plaintext key material is retained or compared with early exit.
func (c quotaConfig) allowsClientKey(key string) bool {
	if len(c.clientKeys) == 0 || key == "" {
		return false
	}
	digest := quotaKeyDigest(key)
	matched := 0
	for stored := range c.clientKeys {
		matched |= subtle.ConstantTimeCompare(digest[:], stored[:])
	}
	return matched == 1
}

func quotaKeyDigest(key string) [32]byte {
	return sha256.Sum256([]byte(key))
}

func quotaFileSizeWithin(path string, max int64) (int64, error) {
	info, errStat := os.Stat(path)
	if errStat != nil {
		return 0, fmt.Errorf("stat config: %w", errStat)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("config is not a regular file")
	}
	if info.Size() > max {
		return 0, fmt.Errorf("config exceeds size bound")
	}
	return info.Size(), nil
}

func quotaReadBoundedFile(path string, max int64) ([]byte, error) {
	file, errOpen := os.Open(path)
	if errOpen != nil {
		return nil, fmt.Errorf("open config: %w", errOpen)
	}
	defer func() { _ = file.Close() }()
	info, errStat := file.Stat()
	if errStat != nil {
		return nil, fmt.Errorf("stat config: %w", errStat)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("config is not a regular file")
	}
	data, errRead := io.ReadAll(io.LimitReader(file, max+1))
	if errRead != nil {
		return nil, fmt.Errorf("read config: %w", errRead)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("config exceeds size bound")
	}
	return data, nil
}

// readQuotaConfig reads path (the CPA config file) and derives the minimal
// quotaConfig. It fails closed: any error returns a zero config with error,
// and no partial credential material escapes. Errors never embed file
// contents, key material, or upstream data.
func readQuotaConfig(path string) (quotaConfig, error) {
	if strings.TrimSpace(path) == "" {
		return quotaConfig{}, fmt.Errorf("config path is empty")
	}
	cleanPath := filepath.Clean(path)
	if _, errSize := quotaFileSizeWithin(cleanPath, quotaMaxConfigBytes); errSize != nil {
		return quotaConfig{}, errSize
	}
	data, errRead := quotaReadBoundedFile(cleanPath, quotaMaxConfigBytes)
	if errRead != nil {
		return quotaConfig{}, errRead
	}
	parsed, errParse := config.ParseConfigBytes(data)
	if errParse != nil {
		// Parse errors may quote the offending YAML line; do not propagate
		// them verbatim into callers/logs.
		return quotaConfig{}, fmt.Errorf("parse config: %w", quotaSanitizedParseError(errParse))
	}
	if parsed == nil {
		return quotaConfig{}, fmt.Errorf("parse config: empty result")
	}

	out := quotaConfig{
		loopback:   quotaLoopbackHost(parsed.Host),
		clientKeys: make(map[[32]byte]struct{}),
	}
	for _, key := range parsed.APIKeys {
		key = strings.TrimSpace(key)
		if key == "" || len(key) > quotaMaxKeyBytes {
			continue
		}
		if len(out.clientKeys) >= quotaMaxClientKeys {
			break
		}
		out.clientKeys[quotaKeyDigest(key)] = struct{}{}
	}

	// CommandCode (GOAT): enabled openai-compatibility groups whose base URL
	// is exactly the GOAT provider URL. CPA synthesizes these as auths with
	// ID prefix "openai-compatibility:" and source "config:<name>[<token>]";
	// we reproduce that shape locally, in-process only.
	for groupIndex := range parsed.OpenAICompatibility {
		group := &parsed.OpenAICompatibility[groupIndex]
		if group.Disabled {
			continue
		}
		if strings.TrimSpace(group.BaseURL) != quotaGoatConfigBaseURL {
			continue
		}
		providerName := strings.ToLower(strings.TrimSpace(group.Name))
		if providerName == "" {
			providerName = "openai-compatibility"
		}
		for _, entry := range group.APIKeyEntries {
			apiKey := strings.TrimSpace(entry.APIKey)
			if apiKey == "" || len(apiKey) > quotaMaxKeyBytes {
				continue
			}
			if len(out.goat) >= quotaMaxGoatKeys {
				break
			}
			cred := quotaGoatCredential{
				apiKey:   apiKey,
				proxyURL: strings.TrimSpace(entry.ProxyURL),
			}
			synth := &coreauth.Auth{
				ID:       "openai-compatibility:" + providerName,
				Provider: quotaCompatProviderKey(providerName),
				Status:   coreauth.StatusActive,
				ProxyURL: cred.proxyURL,
				Attributes: map[string]string{
					"source":      "config:" + providerName,
					"api_key":     apiKey,
					"base_url":    quotaGoatConfigBaseURL,
					"compat_name": group.Name,
				},
			}
			cred.index = quotaBoundedAuthIndex(synth, "openai-compatibility:"+strings.TrimSpace(group.BaseURL)+"+"+apiKey)
			out.goat = append(out.goat, cred)
		}
		if len(out.goat) >= quotaMaxGoatKeys {
			break
		}
	}

	// Codex: standard auth-dir files only (secure local read below).
	authDir, errResolve := quotaResolveAuthDir(parsed.AuthDir)
	if errResolve != nil {
		return quotaConfig{}, errResolve
	}
	out.authDir = authDir
	codex, errCodex := quotaReadCodexAuthDir(authDir)
	if errCodex != nil {
		return quotaConfig{}, errCodex
	}
	out.codex = codex
	return out, nil
}

func quotaSanitizedParseError(err error) error {
	if err == nil {
		return nil
	}
	// Keep the error class only; drop any payload that could echo config
	// contents (YAML decode errors quote source lines).
	msg := err.Error()
	switch {
	case strings.Contains(msg, "empty"):
		return fmt.Errorf("empty config")
	default:
		return fmt.Errorf("invalid config")
	}
}

// quotaCompatProviderKey mirrors util.OpenAICompatibleProviderKey.
func quotaCompatProviderKey(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	const prefix = "openai-compatible-"
	if name == "" {
		return "openai-compatibility"
	}
	if name == "openai-compatibility" || strings.HasPrefix(name, prefix) {
		return name
	}
	return prefix + name
}

// quotaResolveAuthDir mirrors util.ResolveAuthDir (tilde expansion only,
// no symlinks resolution, no env reads beyond the home directory lookup
// that tilde expansion requires).
func quotaResolveAuthDir(authDir string) (string, error) {
	authDir = strings.TrimSpace(authDir)
	if authDir == "" {
		authDir = quotaDefaultAuthDirGem
	}
	if strings.HasPrefix(authDir, "~") {
		homeDir, errHome := os.UserHomeDir()
		if errHome != nil {
			return "", fmt.Errorf("resolve auth dir: %w", errHome)
		}
		remainder := strings.TrimLeft(strings.TrimPrefix(authDir, "~"), "/\\")
		if remainder == "" {
			return filepath.Clean(homeDir), nil
		}
		normalized := strings.ReplaceAll(remainder, "\\", "/")
		return filepath.Clean(filepath.Join(homeDir, filepath.FromSlash(normalized))), nil
	}
	return filepath.Clean(authDir), nil
}

// quotaIsPathWithin reports whether target is inside dir (lexical, after
// cleaning). Used as a first traversal guard; symlink checks follow.
func quotaIsPathWithin(dir, target string) bool {
	rel, errRel := filepath.Rel(dir, target)
	if errRel != nil || rel == "." || rel == "" {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// quotaReadCodexAuthDir reads enabled Codex records from the standard
// auth directory. Strict rules, fail closed per record:
//   - only regular *.json files directly inside the directory;
//   - symlinks (file or directory) are skipped, never followed;
//   - any path escaping the directory is skipped;
//   - oversize/invalid/disabled/non-Codex records are skipped, not fatal
//     to sibling records, but a record that fails to parse contributes
//     nothing (never an assumed-unused account);
//   - unrelated providers (claude, gemini, ...) are skipped entirely.
func quotaReadCodexAuthDir(dir string) ([]quotaCodexCredential, error) {
	dirInfo, errStat := os.Lstat(dir)
	if errStat != nil {
		if os.IsNotExist(errStat) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat auth dir: %w", errStat)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, fmt.Errorf("auth dir is not a plain directory")
	}
	entries, errReadDir := os.ReadDir(dir)
	if errReadDir != nil {
		return nil, fmt.Errorf("read auth dir: %w", errReadDir)
	}
	if len(entries) > quotaMaxAuthDirEntries {
		entries = entries[:quotaMaxAuthDirEntries]
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	var out []quotaCodexCredential
	for _, name := range names {
		if !strings.HasSuffix(strings.ToLower(name), ".json") {
			continue
		}
		// Name must be a plain file name: no separators, no dotfiles tricks.
		if name != filepath.Base(name) || strings.ContainsAny(name, "/\\") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		if !quotaIsPathWithin(dir, fullPath) {
			continue
		}
		cred, ok := quotaReadCodexAuthFile(dir, fullPath, name)
		if !ok {
			continue
		}
		out = append(out, cred)
	}
	return out, nil
}

func quotaReadCodexAuthFile(dir, fullPath, name string) (quotaCodexCredential, bool) {
	info, errStat := os.Lstat(fullPath)
	if errStat != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return quotaCodexCredential{}, false
	}
	if info.Size() > quotaMaxAuthFileBytes {
		return quotaCodexCredential{}, false
	}
	file, errOpen := os.Open(fullPath)
	if errOpen != nil {
		return quotaCodexCredential{}, false
	}
	defer func() { _ = file.Close() }()
	openInfo, errStat2 := file.Stat()
	if errStat2 != nil || !openInfo.Mode().IsRegular() || openInfo.Size() > quotaMaxAuthFileBytes {
		return quotaCodexCredential{}, false
	}
	data, errRead := io.ReadAll(io.LimitReader(file, quotaMaxAuthFileBytes+1))
	if errRead != nil || int64(len(data)) > quotaMaxAuthFileBytes {
		return quotaCodexCredential{}, false
	}
	var record map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	if errDecode := decoder.Decode(&record); errDecode != nil || record == nil {
		return quotaCodexCredential{}, false
	}
	// Exactly one JSON value.
	var trailing any
	if errTrailing := decoder.Decode(&trailing); errTrailing != io.EOF {
		return quotaCodexCredential{}, false
	}
	recordType, _ := record["type"].(string)
	if !strings.EqualFold(strings.TrimSpace(recordType), "codex") {
		return quotaCodexCredential{}, false
	}
	if disabled, okDisabled := record["disabled"].(bool); okDisabled && disabled {
		return quotaCodexCredential{}, false
	}
	proxyURL := ""
	if rawProxy, okProxy := record["proxy_url"].(string); okProxy {
		proxyURL = strings.TrimSpace(rawProxy)
	}

	seedPath := fullPath
	synth := &coreauth.Auth{
		ID:       name,
		Provider: "codex",
		Status:   coreauth.StatusActive,
		ProxyURL: proxyURL,
		FileName: name,
		Attributes: map[string]string{
			"path":   seedPath,
			"source": seedPath,
		},
		Metadata: record,
	}
	index := quotaBoundedAuthIndex(synth, "codex:"+seedPath)
	if index == "" {
		return quotaCodexCredential{}, false
	}
	return quotaCodexCredential{index: index, metadata: record, proxyURL: proxyURL}, true
}

// quotaBoundedAuthIndex derives the same stable index CPA would assign
// (auth.EnsureIndex), falling back to a hash of the supplied seed when the
// synthetic record cannot produce one. The result is validated against the
// pooled-usage ID pattern; anything else is rejected (empty).
func quotaBoundedAuthIndex(synth *coreauth.Auth, fallbackSeed string) string {
	if synth != nil {
		if index := strings.TrimSpace(synth.EnsureIndex()); index != "" && poolUsageIDPattern.MatchString(index) {
			return index
		}
	}
	if fallbackSeed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fallbackSeed))
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 0, 16)
	for _, b := range sum[:8] {
		out = append(out, hexDigits[b>>4], hexDigits[b&0x0f])
	}
	index := string(out)
	if !poolUsageIDPattern.MatchString(index) {
		return ""
	}
	return index
}
