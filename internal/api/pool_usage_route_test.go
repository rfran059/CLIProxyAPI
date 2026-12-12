package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type poolTestProvider struct{ ok bool }

func (p poolTestProvider) Identifier() string { return "test" }
func (p poolTestProvider) Authenticate(_ context.Context, r *http.Request) (*sdkaccess.Result, *sdkaccess.AuthError) {
	if !p.ok {
		return nil, sdkaccess.NewInvalidCredentialError()
	}
	// Require bearer token "good-key" to simulate normal CPA client key.
	auth := r.Header.Get("Authorization")
	if auth != "Bearer good-key" {
		return nil, sdkaccess.NewInvalidCredentialError()
	}
	return &sdkaccess.Result{Provider: "test", Principal: "good-key"}, nil
}

func poolUsageTestServer(providers []sdkaccess.Provider, collect func(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow) *Server {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	mgr := sdkaccess.NewManager()
	if providers != nil {
		mgr.SetProviders(providers)
	}
	s := &Server{engine: engine, accessManager: mgr}
	// inject mock collector
	st := s.getPoolUsageState()
	if collect != nil {
		st.collectFn = collect
	}
	v1 := engine.Group("/v1")
	// Intentionally DO NOT add AuthMiddleware here; route's strict middleware must do it.
	s.registerPoolUsageRoute(v1)
	return s
}

func poolReq(remote, auth string, fwd map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/v1/pool-usage", nil)
	if remote != "" {
		req.RemoteAddr = remote
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	for k, v := range fwd {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	return recWithReq(req, rec)
}

// helper indirection to keep signature simple
var lastPoolServer *Server

func recWithReq(req *http.Request, rec *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	if lastPoolServer != nil {
		lastPoolServer.engine.ServeHTTP(rec, req)
	}
	return rec
}

func doPool(s *Server, remote, auth string, fwd map[string]string) *httptest.ResponseRecorder {
	lastPoolServer = s
	req := httptest.NewRequest(http.MethodGet, "/v1/pool-usage", nil)
	if remote != "" {
		req.RemoteAddr = remote
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	for k, v := range fwd {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.engine.ServeHTTP(rec, req)
	return rec
}

func TestPoolUsageLoopbackAndAuth(t *testing.T) {
	collect := func(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow {
		return []poolUsageWindow{{Vendor: "Codex", Window: "5h", Used: 10, Capacity: 100, Reported: 1, Accounts: 1, TightestRemaining: 90}}
	}
	s := poolUsageTestServer([]sdkaccess.Provider{poolTestProvider{ok: true}}, collect)

	// loopback + good key -> 200 exact shape
	rec := doPool(s, "127.0.0.1:5555", "Bearer good-key", nil)
	if rec.Code != 200 {
		t.Fatalf("loopback+good: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"windows"`) || !strings.Contains(body, `"vendor":"Codex"`) || !strings.Contains(body, `"tightest_remaining":90`) {
		t.Fatalf("body shape: %s", body)
	}
	// must not leak extras: no api key / index fields
	for _, bad := range []string{"good-key", "auth_index", "api_key", "principal"} {
		if strings.Contains(body, bad) {
			t.Fatalf("leaked %q in %s", bad, body)
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control %q", rec.Header().Get("Cache-Control"))
	}

	// non-loopback + good key -> 403
	rec = doPool(s, "203.0.113.9:5555", "Bearer good-key", nil)
	if rec.Code != 403 {
		t.Fatalf("non-loopback: %d %s", rec.Code, rec.Body.String())
	}

	// loopback + no key -> 401
	rec = doPool(s, "127.0.0.1:5555", "", nil)
	if rec.Code != 401 {
		t.Fatalf("no key: %d %s", rec.Code, rec.Body.String())
	}

	// loopback + bad key -> 401
	rec = doPool(s, "127.0.0.1:5555", "Bearer wrong", nil)
	if rec.Code != 401 {
		t.Fatalf("bad key: %d %s", rec.Code, rec.Body.String())
	}

	// forwarding headers must NOT bypass loopback: remote non-loopback + XFF loopback -> 403
	rec = doPool(s, "203.0.113.9:5555", "Bearer good-key", map[string]string{"X-Forwarded-For": "127.0.0.1", "X-Real-IP": "127.0.0.1", "Forwarded": "for=127.0.0.1"})
	if rec.Code != 403 {
		t.Fatalf("xff bypass: %d %s", rec.Code, rec.Body.String())
	}

	// IPv6 loopback ok
	// need fresh server to avoid cache masking? cache still ok, just check status
	rec = doPool(s, "[::1]:5555", "Bearer good-key", nil)
	if rec.Code != 200 {
		t.Fatalf("ipv6 loopback: %d %s", rec.Code, rec.Body.String())
	}

	// empty RemoteAddr -> 403 (fail closed)
	rec = doPool(s, "", "Bearer good-key", map[string]string{"X-Forwarded-For": "127.0.0.1"})
	// httptest default RemoteAddr is 192.0.2.1:1234 when not set? Our doPool sets only if non-empty, so default remains non-loopback.
	if rec.Code != 403 {
		t.Fatalf("empty/default remote: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPoolUsageNoAuthFallback(t *testing.T) {
	collect := func(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow {
		return []poolUsageWindow{{Vendor: "Codex", Window: "5h", Used: 1, Capacity: 10, Reported: 1, Accounts: 1, TightestRemaining: 9}}
	}
	// nil manager / zero providers -> 401 even loopback with any header
	s := poolUsageTestServer(nil, collect)
	rec := doPool(s, "127.0.0.1:5555", "Bearer good-key", nil)
	if rec.Code != 401 {
		t.Fatalf("zero providers: %d %s", rec.Code, rec.Body.String())
	}
	// nil accessManager
	gin.SetMode(gin.TestMode)
	s2 := &Server{engine: gin.New(), accessManager: nil}
	st := s2.getPoolUsageState()
	st.collectFn = collect
	v1 := s2.engine.Group("/v1")
	s2.registerPoolUsageRoute(v1)
	rec = doPool(s2, "127.0.0.1:5555", "Bearer good-key", nil)
	if rec.Code != 401 {
		t.Fatalf("nil manager: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPoolUsageCacheAndSanitize(t *testing.T) {
	calls := 0
	collect := func(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow {
		calls++
		return []poolUsageWindow{
			{Vendor: "Codex", Window: "5h", Used: 10, Capacity: 100, Reported: 2, Accounts: 2, TightestRemaining: 5},
			{Vendor: "Evil", Window: "5h", Used: 999, Capacity: 999, Reported: 1, Accounts: 1, TightestRemaining: 0},
			{Vendor: "CommandCode", Window: "yearly", Used: 1, Capacity: 10, Reported: 1, Accounts: 1, TightestRemaining: 9},
			{Vendor: "CommandCode", Window: "weekly", Used: 3, Capacity: 30, Reported: 1, Accounts: 1, TightestRemaining: 27},
		}
	}
	s := poolUsageTestServer([]sdkaccess.Provider{poolTestProvider{ok: true}}, collect)
	rec := doPool(s, "127.0.0.1:1", "Bearer good-key", nil)
	if rec.Code != 200 || calls != 1 {
		t.Fatalf("first: %d calls=%d %s", rec.Code, calls, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "Evil") || strings.Contains(body, "yearly") {
		t.Fatalf("sanitize failed: %s", body)
	}
	// second within TTL -> cached, no new collect
	rec = doPool(s, "127.0.0.1:1", "Bearer good-key", nil)
	if calls != 1 {
		t.Fatalf("cache: calls=%d want 1", calls)
	}
	// expire cache by advancing now
	st := s.getPoolUsageState()
	st.mu.Lock()
	if st.entry != nil {
		st.entry.at = st.now().Add(-2 * time.Minute)
	}
	st.mu.Unlock()
	rec = doPool(s, "127.0.0.1:1", "Bearer good-key", nil)
	if calls != 2 {
		t.Fatalf("expiry: calls=%d want 2 body=%s", calls, rec.Body.String())
	}
}

func TestPoolUsageDeadline(t *testing.T) {
	var sawDeadline bool
	collect := func(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow {
		_, sawDeadline = ctx.Deadline()
		return nil
	}
	s := poolUsageTestServer([]sdkaccess.Provider{poolTestProvider{ok: true}}, collect)
	rec := doPool(s, "127.0.0.1:1", "Bearer good-key", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if !sawDeadline {
		t.Fatal("collector context has no deadline")
	}
	// empty windows => {"windows":[]} not null
	if strings.TrimSpace(rec.Body.String()) != `{"windows":[]}` {
		t.Fatalf("empty body: %s", rec.Body.String())
	}
}

func TestIsLoopbackPeerRawOnly(t *testing.T) {
	cases := []struct {
		remote string
		want   bool
	}{
		{"127.0.0.1:1", true},
		{"127.0.0.2:1", true},
		{"[::1]:1", true},
		{"203.0.113.1:1", false},
		{"192.168.1.5:1", false},
		{"", false},
		{"localhost:1", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = tc.remote
		// even with forwarding headers, must not change result
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		if got := isLoopbackPeer(req); got != tc.want {
			t.Errorf("%q got %v want %v", tc.remote, got, tc.want)
		}
	}
}
