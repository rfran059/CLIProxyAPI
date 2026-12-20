package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/idna"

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
	// endpointID is the stable config endpoint identity used only to map
	// reported built-in CommandCode quota back to the matching active
	// dashboard endpoint row. It is never serialized or logged.
	endpointID string
}

// quotaCodexCredential is one enabled Codex OAuth record read from the
// standard auth directory. Metadata is the decoded auth JSON (bounded).
type quotaCodexCredential struct {
	index    string
	metadata map[string]any
	proxyURL string
}

// quotaOpenAIGroup is the credential-free config metadata required by the
// active-endpoint dashboard: display name, synthesized provider key, base URL
// host, enabled state, whether it is the built-in CommandCode/GOAT group, the
// stable provider+base-URL identity, and current enabled key auth indices.
// API keys and proxies are never retained here.
type quotaOpenAIGroup struct {
	Name       string
	Provider   string
	BaseURL    string
	Host       string
	Disabled   bool
	IsGoat     bool
	identity   string
	keyIndices []string
}

// quotaOpenAIEndpointIdentity builds the stable, non-display endpoint
// identity for an openai-compatibility config group. It never uses the
// display group name; base URL userinfo/query/fragment are stripped before
// including scheme, host, port and base path.
func quotaOpenAIEndpointIdentity(providerKey, baseURL string) string {
	return "openai-compatibility\x00" + strings.TrimSpace(providerKey) + "\x00" + quotaCanonicalEndpointBase(baseURL)
}

// quotaEndpointHostnameUsable reports whether an unbracketed hostname is an
// IPv4 literal or a valid DNS hostname after the module's existing IDNA
// lookup normalization (golang.org/x/net/idna Lookup.ToASCII, the same
// normalizer used by the core; no DNS/network lookup is performed). IDNA
// normalization runs before root-dot handling so a fullwidth/IDNA separator
// ending an absolute name (buecher.example<U+3002>) maps to the ASCII root dot
// and validates like example.com.; exactly one trailing ASCII root dot is then
// stripped from the normalized FQDN before label validation. Empty labels are
// rejected (leading-dot .example.com, interior-dot example..test, and repeated
// or mixed trailing separators after normalization such as example.com.. and
// example.com<U+3002>.); normal example.com, single-label localhost, and
// punycode xn-- labels remain accepted. ASCII LDH syntax and lengths are
// enforced on the normalized host: each label is 1..63 chars, the total host
// is <=253 chars excluding the optional root dot, labels start/end
// alphanumeric, and interior chars are letters/digits/hyphen.
func quotaEndpointHostnameUsable(host string) bool {
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	ascii, errIDNA := idna.Lookup.ToASCII(host)
	if errIDNA != nil || ascii == "" {
		return false
	}
	ascii = strings.TrimSuffix(ascii, ".")
	if ascii == "" || len(ascii) > 253 {
		return false
	}
	for _, label := range strings.Split(ascii, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			b := label[i]
			if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-') {
				return false
			}
		}
	}
	return true
}

// quotaEndpointAuthorityUsable validates the parsed URL's complete authority:
// an unbracketed host may contain at most one colon (host:port), while a
// bracketed authority must be a valid IPv6 literal with either no suffix or
// exactly one :port suffix. This rejects malformed multiple-colon hosts such
// as example.test:80:90, missing brackets, and bracket/port junk even when a
// URL parser leaves Hostname()/Port() partially populated.
func quotaEndpointAuthorityUsable(parsed *url.URL) bool {
	if parsed == nil {
		return false
	}
	authority := parsed.Host
	if authority == "" || strings.TrimSpace(authority) != authority || strings.ContainsAny(authority, "	\r\n\v\f ") {
		return false
	}
	host := ""
	port := ""
	hasPort := false
	if strings.HasPrefix(authority, "[") {
		closeBracket := strings.IndexByte(authority, ']')
		if closeBracket < 0 {
			return false
		}
		host = authority[1:closeBracket]
		rest := authority[closeBracket+1:]
		if rest != "" {
			if rest[0] != ':' {
				return false
			}
			port = rest[1:]
			if port == "" {
				return false
			}
			hasPort = true
		}
		if strings.ContainsAny(host, "[]") || strings.ContainsAny(port, ":[]") {
			return false
		}
		ipHost := host
		if zone := strings.IndexByte(ipHost, '%'); zone >= 0 {
			if zone == 0 || zone == len(ipHost)-1 {
				return false
			}
			ipHost = ipHost[:zone]
		}
		if !strings.Contains(ipHost, ":") || net.ParseIP(ipHost) == nil {
			return false
		}
	} else {
		if strings.ContainsAny(authority, "[]") || strings.Count(authority, ":") > 1 {
			return false
		}
		if colon := strings.IndexByte(authority, ':'); colon >= 0 {
			host = authority[:colon]
			port = authority[colon+1:]
			if port == "" {
				return false
			}
			hasPort = true
		} else {
			host = authority
		}
		if parsed.Hostname() == "" || !quotaEndpointHostnameUsable(host) {
			return false
		}
	}
	if host == "" || strings.ContainsAny(host, "\\/") || parsed.Hostname() == "" {
		return false
	}
	if hasPort {
		number, errPort := strconv.Atoi(port)
		if errPort != nil || number < 1 || number > 65535 || parsed.Port() != port {
			return false
		}
	} else if parsed.Port() != "" {
		return false
	}
	return true
}

// quotaEndpointBaseURLUsable reports whether a configured generic endpoint
// base is absolute HTTP(S) with a valid complete authority and, when present,
// an in-range TCP port (1..65535). Core config sanitization only trims nonempty
// base URLs, so discovery applies this eligibility gate before assigning
// active credential indices; malformed, relative, scheme-less, hostless,
// malformed-authority, out-of-range-port and non-HTTP(S) bases must never
// appear as enabled idle rows.
func quotaEndpointBaseURLUsable(baseURL string) bool {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return false
	}
	parsed, errParse := url.Parse(raw)
	if errParse != nil || !parsed.IsAbs() || !quotaEndpointAuthorityUsable(parsed) {
		return false
	}
	return strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")
}

func quotaEndpointHostPreservingZoneCase(hostPort string) string {
	if hostPort == "" {
		return ""
	}
	lowerHostPreservingZone := func(host string) string {
		if pct := strings.IndexByte(host, '%'); pct >= 0 && strings.Contains(host[:pct], ":") {
			return strings.ToLower(host[:pct]) + host[pct:]
		}
		return strings.ToLower(host)
	}
	if strings.HasPrefix(hostPort, "[") {
		closeBracket := strings.IndexByte(hostPort, ']')
		if closeBracket < 0 {
			return strings.ToLower(hostPort)
		}
		return "[" + lowerHostPreservingZone(hostPort[1:closeBracket]) + hostPort[closeBracket:]
	}
	return lowerHostPreservingZone(hostPort)
}

func quotaCanonicalEndpointBase(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return ""
	}
	u, errParse := url.Parse(raw)
	if errParse != nil || u.Scheme == "" || u.Host == "" {
		cleaned := raw
		if at := strings.LastIndex(cleaned, "@"); at >= 0 {
			cleaned = cleaned[at+1:]
		}
		if q := strings.IndexAny(cleaned, "?#"); q >= 0 {
			cleaned = cleaned[:q]
		}
		return cleaned
	}
	// net/url has already decoded one level of authority escaping (for example
	// a URI zone delimiter %25 becomes %). Lowercase only the case-insensitive
	// host/IP portion; preserve a scoped IPv6 zone identifier byte-for-byte so
	// ethA and etha remain distinct interfaces/endpoints. Do not unescape again.
	host := quotaEndpointHostPreservingZoneCase(u.Host)
	path := strings.TrimRight(u.EscapedPath(), "/")
	return strings.ToLower(u.Scheme) + "://" + host + path
}

// quotaConfig is the minimal plugin-local snapshot derived from the CPA
// config file plus the standard auth directory.
//
// clientKeys holds the existing static CPA API keys (access.api-keys),
// hashed only for constant-time comparison; plaintext is never retained.
// openaiGroups and codexIndices describe active endpoint metadata for
// the dashboard; they carry no credential material.
type quotaConfig struct {
	loopback     bool
	clientKeys   map[[32]byte]struct{}
	goat         []quotaGoatCredential
	codex        []quotaCodexCredential
	openaiGroups []quotaOpenAIGroup
	codexIndices []string
	authDir      string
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

	// Active endpoint metadata (credential-free) for the dashboard's current
	// enabled keyed openai-compatibility groups. This is discovery only: no
	// quota probing or credential admission is derived from it here.
	out.openaiGroups = make([]quotaOpenAIGroup, 0, len(parsed.OpenAICompatibility))
	for groupIndex := range parsed.OpenAICompatibility {
		group := &parsed.OpenAICompatibility[groupIndex]
		name := strings.TrimSpace(group.Name)
		if name == "" {
			name = "openai-compatibility"
		}
		provider := quotaCompatProviderKey(name)
		baseURL := strings.TrimSpace(group.BaseURL)
		host := ""
		if u, errParseURL := url.Parse(baseURL); errParseURL == nil {
			host = strings.TrimSpace(u.Hostname())
		}
		out.openaiGroups = append(out.openaiGroups, quotaOpenAIGroup{
			Name:     name,
			Provider: provider,
			BaseURL:  baseURL,
			Host:     host,
			Disabled: group.Disabled,
			IsGoat:   baseURL == quotaGoatConfigBaseURL,
			identity: quotaOpenAIEndpointIdentity(provider, baseURL),
		})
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
			cred.endpointID = quotaOpenAIEndpointIdentity(quotaCompatProviderKey(providerName), strings.TrimSpace(group.BaseURL))
			out.goat = append(out.goat, cred)
		}
		if len(out.goat) >= quotaMaxGoatKeys {
			break
		}
	}

	// Enabled keyed group auth indices for active endpoint rows. This is
	// credential discovery only (no generic quota probing): disabled, keyless,
	// invalid-key and ineligible-base groups never create active rows.
	for groupIndex := range parsed.OpenAICompatibility {
		if groupIndex >= len(out.openaiGroups) {
			break
		}
		group := &parsed.OpenAICompatibility[groupIndex]
		if group.Disabled {
			continue
		}
		baseURL := strings.TrimSpace(group.BaseURL)
		if !quotaEndpointBaseURLUsable(baseURL) {
			continue
		}
		groupName := strings.TrimSpace(group.Name)
		if groupName == "" {
			groupName = "openai-compatibility"
		}
		providerName := strings.ToLower(groupName)
		providerKey := quotaCompatProviderKey(providerName)
		seenIndex := map[string]bool{}
		for _, entry := range group.APIKeyEntries {
			key := strings.TrimSpace(entry.APIKey)
			if key == "" || len(key) > quotaMaxKeyBytes {
				continue
			}
			synth := &coreauth.Auth{
				ID:       "openai-compatibility:" + providerName,
				Provider: providerKey,
				Status:   coreauth.StatusActive,
				ProxyURL: strings.TrimSpace(entry.ProxyURL),
				Attributes: map[string]string{
					"source":      "config:" + providerName,
					"api_key":     key,
					"base_url":    baseURL,
					"compat_name": group.Name,
				},
			}
			index := quotaBoundedAuthIndex(synth, "openai-compatibility:"+baseURL+"+"+key)
			if index == "" || seenIndex[index] {
				continue
			}
			seenIndex[index] = true
			out.openaiGroups[groupIndex].keyIndices = append(out.openaiGroups[groupIndex].keyIndices, index)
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
	out.codexIndices = make([]string, 0, len(codex))
	for _, cred := range codex {
		if cred.index != "" {
			out.codexIndices = append(out.codexIndices, cred.index)
		}
	}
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
