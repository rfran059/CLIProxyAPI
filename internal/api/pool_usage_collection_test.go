package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// fakePoolTransport routes synthetic replies by the synthetic bearer token
// placed on the request by the collector. It never touches the network.
type fakePoolTransport struct {
	mu      sync.Mutex
	routes  map[string]func(req *http.Request) *http.Response
	calls   []string // "token|method|url"
	headers []http.Header
	cur     atomic.Int32
	maxCur  atomic.Int32
	delay   time.Duration
}

func (f *fakePoolTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	current := f.cur.Add(1)
	for {
		observed := f.maxCur.Load()
		if current <= observed || f.maxCur.CompareAndSwap(observed, current) {
			break
		}
	}
	defer f.cur.Add(-1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	f.calls = append(f.calls, token+"|"+req.Method+"|"+req.URL.String())
	f.headers = append(f.headers, req.Header.Clone())
	handler := f.routes[token]
	f.mu.Unlock()
	if handler == nil {
		return poolTestResponse(http.StatusNotFound, `{"error":"no route"}`), nil
	}
	return handler(req), nil
}

func (f *fakePoolTransport) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakePoolTransport) callsFor(token string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0)
	for _, call := range f.calls {
		if strings.HasPrefix(call, token+"|") {
			out = append(out, call)
		}
	}
	return out
}

func poolTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func poolTestInstall(t *testing.T, transport *fakePoolTransport) {
	t.Helper()
	previous := poolUsageRoundTripperFor
	poolUsageRoundTripperFor = func(auth *coreauth.Auth) http.RoundTripper { return transport }
	t.Cleanup(func() { poolUsageRoundTripperFor = previous })
}

func poolTestCodexAuth(id, index, token, account string) *coreauth.Auth {
	metadata := map[string]any{"access_token": token}
	if account != "" {
		metadata["account_id"] = account
	}
	return &coreauth.Auth{
		ID:       id,
		Index:    index,
		Provider: "codex",
		Status:   coreauth.StatusActive,
		Metadata: metadata,
	}
}

func poolTestGoatAuth(id, index, apiKey string) *coreauth.Auth {
	return &coreauth.Auth{
		ID:       "openai-compatibility:" + id,
		Index:    index,
		Provider: "openai-compatibility",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"source":   "config:commandcode",
			"api_key":  apiKey,
			"base_url": "https://api.commandcode.ai/provider/v1",
		},
	}
}

func poolTestFind(t *testing.T, windows []poolUsageWindow, vendor, window string) poolUsageWindow {
	t.Helper()
	for _, row := range windows {
		if row.Vendor == vendor && row.Window == window {
			return row
		}
	}
	t.Fatalf("missing window %s/%s in %+v", vendor, window, windows)
	return poolUsageWindow{}
}

func poolTestCodexBody(primaryUsed, weeklyUsed any) string {
	return `{"rate_limit":{"primary_window":{"used_percent":` + poolTestJSONValue(primaryUsed) +
		`,"limit_window_seconds":18000},"secondary_window":{"used_percent":` + poolTestJSONValue(weeklyUsed) +
		`,"limit_window_seconds":604800}}}`
}

func poolTestJSONValue(value any) string {
	if value == nil {
		return "null"
	}
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func poolTestGoatWhoami(email string) string {
	return `{"success":true,"user":{"email":` + poolTestJSONValue(email) + `},"org":{"login":"acme"}}`
}

const poolTestGoatSubscription = `{"success":true,"data":{"planId":"individual-goat"}}`

func poolTestGoatCredits(fiveUsed, fiveCap, weeklyUsed, weeklyCap, monthlyRemaining any) string {
	return `{"windowLimits":{"limited":true,` +
		`"fiveHour":{"used":` + poolTestJSONValue(fiveUsed) + `,"cap":` + poolTestJSONValue(fiveCap) + `},` +
		`"weekly":{"used":` + poolTestJSONValue(weeklyUsed) + `,"cap":` + poolTestJSONValue(weeklyCap) + `}},` +
		`"credits":{"monthlyCredits":` + poolTestJSONValue(monthlyRemaining) + `}}`
}

func TestCollectPoolUsageCodexPooling(t *testing.T) {
	transport := &fakePoolTransport{routes: map[string]func(req *http.Request) *http.Response{
		"synthetic-codex-token-a": func(req *http.Request) *http.Response {
			if req.URL.String() != "https://chatgpt.com/backend-api/wham/usage" {
				t.Errorf("codex url = %s", req.URL.String())
			}
			if got := req.Header.Get("Chatgpt-Account-Id"); got != "acct-alpha" {
				t.Errorf("chatgpt account header = %q, want acct-alpha", got)
			}
			if got := req.Header.Get("User-Agent"); got != "codex-tui/0.149.1 (Windows)" {
				t.Errorf("user agent = %q", got)
			}
			return poolTestResponse(http.StatusOK, poolTestCodexBody(10, 20))
		},
		"synthetic-codex-token-b": func(req *http.Request) *http.Response {
			return poolTestResponse(http.StatusOK, poolTestCodexBody(40, 5))
		},
	}}
	poolTestInstall(t, transport)

	auths := []*coreauth.Auth{
		poolTestCodexAuth("codex-a", "idxcodexa1", "synthetic-codex-token-a", "acct-alpha"),
		poolTestCodexAuth("codex-b", "idxcodexb1", "synthetic-codex-token-b", "acct-beta"),
		poolTestCodexAuth("codex-off", "idxcodexoff1", "synthetic-codex-token-a", "acct-alpha"),
	}
	auths[2].Disabled = true

	windows := collectPoolUsage(context.Background(), auths)
	fiveHour := poolTestFind(t, windows, "Codex", "5h")
	if fiveHour.Used != 50 || fiveHour.Capacity != 200 || fiveHour.Reported != 2 || fiveHour.Accounts != 2 || fiveHour.TightestRemaining != 60 {
		t.Fatalf("5h window = %+v", fiveHour)
	}
	weekly := poolTestFind(t, windows, "Codex", "weekly")
	if weekly.Used != 25 || weekly.Capacity != 200 || weekly.Reported != 2 || weekly.TightestRemaining != 80 {
		t.Fatalf("weekly window = %+v", weekly)
	}
	encoded, _ := json.Marshal(windows)
	for _, secret := range []string{"synthetic-codex-token-a", "synthetic-codex-token-b", "acct-alpha", "acct-beta"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("serialized windows leak %q: %s", secret, encoded)
		}
	}
}

func TestCollectPoolUsageCodexDuplicateAccountDedup(t *testing.T) {
	transport := &fakePoolTransport{routes: map[string]func(req *http.Request) *http.Response{
		"synthetic-codex-token-first": func(req *http.Request) *http.Response {
			return poolTestResponse(http.StatusOK, poolTestCodexBody(10, 10))
		},
		"synthetic-codex-token-second": func(req *http.Request) *http.Response {
			return poolTestResponse(http.StatusOK, poolTestCodexBody(90, 90))
		},
	}}
	poolTestInstall(t, transport)

	// Cooled first credential for the same account must yield to the
	// non-cooled duplicate, and the account must be probed only once.
	cooled := poolTestCodexAuth("codex-dup-1", "idxdupone1", "synthetic-codex-token-first", "acct-shared")
	cooled.Unavailable = true
	fresh := poolTestCodexAuth("codex-dup-2", "idxduptwo1", "synthetic-codex-token-second", "acct-shared")

	windows := collectPoolUsage(context.Background(), []*coreauth.Auth{cooled, fresh})
	fiveHour := poolTestFind(t, windows, "Codex", "5h")
	if fiveHour.Accounts != 1 || fiveHour.Reported != 1 || fiveHour.Used != 90 {
		t.Fatalf("dedup window = %+v, want one account using the fresh credential", fiveHour)
	}
	if calls := transport.callsFor("synthetic-codex-token-first"); len(calls) != 0 {
		t.Fatalf("cooled duplicate probed: %v", calls)
	}
	if calls := transport.callsFor("synthetic-codex-token-second"); len(calls) != 1 {
		t.Fatalf("fresh duplicate calls = %v, want exactly one probe", calls)
	}
}

func TestCollectPoolUsageIncompleteReplies(t *testing.T) {
	transport := &fakePoolTransport{routes: map[string]func(req *http.Request) *http.Response{
		"synthetic-codex-token-ok": func(req *http.Request) *http.Response {
			return poolTestResponse(http.StatusOK, poolTestCodexBody(25, 25))
		},
		"synthetic-codex-token-500": func(req *http.Request) *http.Response {
			return poolTestResponse(http.StatusInternalServerError, `{"error":"x"}`)
		},
		"synthetic-codex-token-badjson": func(req *http.Request) *http.Response {
			return poolTestResponse(http.StatusOK, `not-json`)
		},
		"synthetic-codex-token-floatsec": func(req *http.Request) *http.Response {
			// 18000.0 is not an integer window length: no 5h label.
			return poolTestResponse(http.StatusOK, `{"rate_limit":{"primary_window":{"used_percent":99,"limit_window_seconds":18000.0},"secondary_window":{"used_percent":7,"limit_window_seconds":604800}}}`)
		},
		"synthetic-codex-token-redirect": func(req *http.Request) *http.Response {
			resp := poolTestResponse(http.StatusFound, "")
			resp.Header.Set("Location", "https://example.invalid/steal")
			return resp
		},
	}}
	poolTestInstall(t, transport)

	auths := []*coreauth.Auth{
		poolTestCodexAuth("codex-ok", "idxok11111", "synthetic-codex-token-ok", "acct-ok"),
		poolTestCodexAuth("codex-500", "idx5001111", "synthetic-codex-token-500", "acct-500"),
		poolTestCodexAuth("codex-bad", "idxbad1111", "synthetic-codex-token-badjson", "acct-bad"),
		poolTestCodexAuth("codex-float", "idxfloat11", "synthetic-codex-token-floatsec", "acct-float"),
		poolTestCodexAuth("codex-redir", "idxredir11", "synthetic-codex-token-redirect", "acct-redir"),
	}
	windows := collectPoolUsage(context.Background(), auths)

	fiveHour := poolTestFind(t, windows, "Codex", "5h")
	if fiveHour.Accounts != 5 || fiveHour.Reported != 1 || fiveHour.Used != 25 || fiveHour.Capacity != 100 {
		t.Fatalf("incomplete 5h window = %+v, want 1 of 5 reported", fiveHour)
	}
	weekly := poolTestFind(t, windows, "Codex", "weekly")
	if weekly.Accounts != 5 || weekly.Reported != 2 || weekly.Used != 32 {
		t.Fatalf("incomplete weekly window = %+v, want 2 of 5 reported (ok + float-seconds weekly)", weekly)
	}
	if calls := transport.callsFor("synthetic-codex-token-redirect"); len(calls) != 1 {
		t.Fatalf("redirect was followed: %v", calls)
	}
	for _, call := range transport.calls {
		if strings.Contains(call, "example.invalid") {
			t.Fatalf("collector followed redirect to %s", call)
		}
	}
}

func TestCollectPoolUsageGoatPoolingAndDedup(t *testing.T) {
	goatRoute := func(whoami, credits string) map[string]func(req *http.Request) *http.Response {
		return map[string]func(req *http.Request) *http.Response{
			"whoami": func(req *http.Request) *http.Response {
				return poolTestResponse(http.StatusOK, whoami)
			},
			"credits": func(req *http.Request) *http.Response {
				return poolTestResponse(http.StatusOK, credits)
			},
		}
	}
	_ = goatRoute
	transport := &fakePoolTransport{routes: map[string]func(req *http.Request) *http.Response{}}
	addGoat := func(token, email, credits string) {
		transport.routes[token] = func(req *http.Request) *http.Response {
			switch req.URL.Path {
			case "/alpha/whoami":
				if req.URL.Query().Get("limits") != "1" {
					t.Errorf("whoami query = %s", req.URL.RawQuery)
				}
				return poolTestResponse(http.StatusOK, poolTestGoatWhoami(email))
			case "/alpha/billing/subscriptions":
				return poolTestResponse(http.StatusOK, poolTestGoatSubscription)
			case "/alpha/billing/credits":
				return poolTestResponse(http.StatusOK, credits)
			default:
				t.Errorf("unexpected goat url %s", req.URL.String())
				return poolTestResponse(http.StatusNotFound, `{}`)
			}
		}
	}
	addGoat("synthetic-goat-key-a", "Person@Example.com", poolTestGoatCredits(10, 100, 20, 200, 56))
	addGoat("synthetic-goat-key-a-dup", " person@example.com ", poolTestGoatCredits(99, 100, 99, 200, 0))
	addGoat("synthetic-goat-key-b", "second@example.com", poolTestGoatCredits(30, 100, 60, 200, 35))
	poolTestInstall(t, transport)

	auths := []*coreauth.Auth{
		poolTestGoatAuth("goat-a", "idxgoata11", "synthetic-goat-key-a"),
		poolTestGoatAuth("goat-a-dup", "idxgoatadup", "synthetic-goat-key-a-dup"),
		poolTestGoatAuth("goat-b", "idxgoatb11", "synthetic-goat-key-b"),
	}
	windows := collectPoolUsage(context.Background(), auths)

	fiveHour := poolTestFind(t, windows, "CommandCode", "5h")
	if fiveHour.Used != 40 || fiveHour.Capacity != 200 || fiveHour.Reported != 2 || fiveHour.Accounts != 2 || fiveHour.TightestRemaining != 70 {
		t.Fatalf("goat 5h window = %+v", fiveHour)
	}
	weekly := poolTestFind(t, windows, "CommandCode", "weekly")
	if weekly.Used != 80 || weekly.Capacity != 400 || weekly.TightestRemaining != 70 {
		t.Fatalf("goat weekly window = %+v", weekly)
	}
	monthly := poolTestFind(t, windows, "CommandCode", "monthly")
	// A: remaining 56 of 70 => used 14. B: remaining 35 => used 35.
	if monthly.Used != 49 || monthly.Capacity != 140 || monthly.Reported != 2 || monthly.TightestRemaining != 50 {
		t.Fatalf("goat monthly window = %+v", monthly)
	}
	if calls := transport.callsFor("synthetic-goat-key-a-dup"); len(calls) != 1 {
		t.Fatalf("duplicate goat account probed beyond whoami: %v", calls)
	}
	encoded, _ := json.Marshal(windows)
	for _, secret := range []string{"synthetic-goat-key-a", "synthetic-goat-key-b", "example.com", "acme"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("serialized windows leak %q: %s", secret, encoded)
		}
	}
}

func TestCollectPoolUsageGoatIncompleteAndNonGoat(t *testing.T) {
	transport := &fakePoolTransport{routes: map[string]func(req *http.Request) *http.Response{}}
	addGoat := func(token string, whoamiStatus int, whoami string, subscription, credits string) {
		transport.routes[token] = func(req *http.Request) *http.Response {
			switch req.URL.Path {
			case "/alpha/whoami":
				return poolTestResponse(whoamiStatus, whoami)
			case "/alpha/billing/subscriptions":
				return poolTestResponse(http.StatusOK, subscription)
			case "/alpha/billing/credits":
				return poolTestResponse(http.StatusOK, credits)
			default:
				return poolTestResponse(http.StatusNotFound, `{}`)
			}
		}
	}
	addGoat("synthetic-goat-ok", http.StatusOK, poolTestGoatWhoami("ok@example.com"), poolTestGoatSubscription, poolTestGoatCredits(25, 50, 10, 100, 70))
	addGoat("synthetic-goat-nonwhoami", http.StatusUnauthorized, `{"error":"x"}`, poolTestGoatSubscription, poolTestGoatCredits(1, 1, 1, 1, 1))
	addGoat("synthetic-goat-nongoat", http.StatusOK, poolTestGoatWhoami("other@example.com"), `{"success":true,"data":{"planId":"team-plan"}}`, poolTestGoatCredits(90, 100, 90, 100, 0))
	addGoat("synthetic-goat-badcredits", http.StatusOK, poolTestGoatWhoami("bad@example.com"), poolTestGoatSubscription, `{"success":true}`)
	poolTestInstall(t, transport)

	auths := []*coreauth.Auth{
		poolTestGoatAuth("goat-ok", "idxgoatok1", "synthetic-goat-ok"),
		poolTestGoatAuth("goat-unident", "idxgoatun1", "synthetic-goat-nonwhoami"),
		poolTestGoatAuth("goat-nongoat", "idxgoatnong1", "synthetic-goat-nongoat"),
		poolTestGoatAuth("goat-badcred", "idxgoatbad1", "synthetic-goat-badcredits"),
	}
	windows := collectPoolUsage(context.Background(), auths)

	// Unidentified counts as missing; confirmed non-GOAT is excluded.
	// Pool = ok (reported) + unidentified (missing) + badcredits (empty).
	fiveHour := poolTestFind(t, windows, "CommandCode", "5h")
	if fiveHour.Accounts != 3 || fiveHour.Reported != 1 || fiveHour.Used != 25 || fiveHour.Capacity != 50 || fiveHour.TightestRemaining != 50 {
		t.Fatalf("goat incomplete 5h = %+v, want 1 of 3 reported", fiveHour)
	}
	if calls := transport.callsFor("synthetic-goat-nongoat"); len(calls) != 2 {
		t.Fatalf("non-GOAT calls = %v, want whoami+subscriptions only (no credits probe)", calls)
	}
}

func TestCollectPoolUsageBoundedConcurrencyAndCap(t *testing.T) {
	transport := &fakePoolTransport{
		delay:  15 * time.Millisecond,
		routes: map[string]func(req *http.Request) *http.Response{},
	}
	auths := make([]*coreauth.Auth, 0, 25)
	for index := 0; index < 25; index++ {
		token := "synthetic-codex-cap-" + string(rune('a'+index))
		account := "acct-cap-" + string(rune('a'+index))
		transport.routes[token] = func(req *http.Request) *http.Response {
			return poolTestResponse(http.StatusOK, poolTestCodexBody(1, 1))
		}
		auths = append(auths, poolTestCodexAuth("codex-cap", "idxcap"+string(rune('a'+index))+"x", token, account))
	}
	// Indices must be distinct; rebuild with explicit ids.
	auths = auths[:0]
	for index := 0; index < 25; index++ {
		suffix := string(rune('a' + index))
		auths = append(auths, poolTestCodexAuth("codex-cap-"+suffix, "idxcap"+suffix+"xyz", "synthetic-codex-cap-"+suffix, "acct-cap-"+suffix))
	}
	poolTestInstall(t, transport)

	windows := collectPoolUsage(context.Background(), auths)
	fiveHour := poolTestFind(t, windows, "Codex", "5h")
	if fiveHour.Accounts != 25 || fiveHour.Reported != 20 {
		t.Fatalf("cap window = %+v, want 20 reported of 25 accounts", fiveHour)
	}
	if observed := transport.maxCur.Load(); observed > poolUsageMaxConcurrency {
		t.Fatalf("max concurrency = %d, want <= %d", observed, poolUsageMaxConcurrency)
	}
	if calls := transport.callCount(); calls != 20 {
		t.Fatalf("transport calls = %d, want probed cap 20", calls)
	}
}

func TestCollectPoolUsageEmptyAndDisabled(t *testing.T) {
	transport := &fakePoolTransport{routes: map[string]func(req *http.Request) *http.Response{}}
	poolTestInstall(t, transport)
	if windows := collectPoolUsage(context.Background(), nil); len(windows) != 0 {
		t.Fatalf("nil auths windows = %+v", windows)
	}
	disabled := poolTestCodexAuth("codex-off", "idxoff1111", "synthetic-codex-token-a", "acct-off")
	disabled.Disabled = true
	if windows := collectPoolUsage(context.Background(), []*coreauth.Auth{disabled, nil}); len(windows) != 0 {
		t.Fatalf("disabled windows = %+v", windows)
	}
	if calls := transport.callCount(); calls != 0 {
		t.Fatalf("disabled/nil auths made %d upstream calls", calls)
	}
}
