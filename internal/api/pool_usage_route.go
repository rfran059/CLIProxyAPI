package api

import (
	"context"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Shared cache + deadline for GET /v1/pool-usage.
// Fail closed: no-auth fallback, non-loopback peer, or missing access manager => denied.
// Only raw RemoteAddr is trusted; forwarding headers are ignored entirely.

const (
	poolUsageCacheTTL = 30 * time.Second
	poolUsageDeadline = 8 * time.Second
	poolUsagePath     = "/pool-usage"
)

type poolUsageCacheEntry struct {
	windows []poolUsageWindow
	at      time.Time
}

type poolUsageState struct {
	mu        sync.Mutex
	entry     *poolUsageCacheEntry
	collectFn func(ctx context.Context, auths []*coreauth.Auth) []poolUsageWindow
	ttl       time.Duration
	deadline  time.Duration
	now       func() time.Time
}

func (s *Server) poolUsageStateLocked() *poolUsageState {
	if s.poolUsage == nil {
		s.poolUsage = newPoolUsageState()
	}
	return s.poolUsage
}

func newPoolUsageState() *poolUsageState {
	return &poolUsageState{
		collectFn: collectPoolUsage,
		ttl:       poolUsageCacheTTL,
		deadline:  poolUsageDeadline,
		now:       time.Now,
	}
}

// Default collector is wired through poolUsageCollectFn so tests/aggregator can
// substitute. When aggregator provides collectPoolUsage, that's the default.
var poolUsageCollectFn = collectPoolUsage

func (s *Server) getPoolUsageState() *poolUsageState {
	if s == nil {
		return nil
	}
	s.poolUsageMu.Lock()
	defer s.poolUsageMu.Unlock()
	if s.poolUsage == nil {
		s.poolUsage = &poolUsageState{
			collectFn: poolUsageCollectFn,
			ttl:       poolUsageCacheTTL,
			deadline:  poolUsageDeadline,
			now:       time.Now,
		}
		if s.poolUsage.collectFn == nil {
			s.poolUsage.collectFn = collectPoolUsage
		}
	}
	return s.poolUsage
}

// isLoopbackPeer trusts ONLY raw RemoteAddr. Never ClientIP/X-Forwarded-For.
func isLoopbackPeer(req *http.Request) bool {
	if req == nil || req.RemoteAddr == "" {
		return false
	}
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		host = req.RemoteAddr
	}
	host = strings.TrimSpace(host)
	if h, _, ok := strings.Cut(host, "%"); ok {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

// strictClientAuthMiddleware: fail closed. Unlike AuthMiddleware, nil manager
// or zero providers => 401, never pass-through. Requires a non-nil Result
// with non-empty Principal from a real provider.
func strictClientAuthMiddleware(manager *sdkaccess.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		if manager == nil || len(manager.Providers()) == 0 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Missing API key"})
			return
		}
		result, err := manager.Authenticate(c.Request.Context(), c.Request)
		if err != nil {
			status := err.HTTPStatusCode()
			if status < 400 || status >= 600 {
				status = http.StatusUnauthorized
			}
			c.AbortWithStatusJSON(status, gin.H{"error": err.Message})
			return
		}
		if result == nil || strings.TrimSpace(result.Principal) == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Missing API key"})
			return
		}
		c.Set("userApiKey", result.Principal)
		c.Set("accessProvider", result.Provider)
		c.Next()
	}
}

func loopbackOnlyMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isLoopbackPeer(c.Request) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
			return
		}
		c.Next()
	}
}

// sanitizePoolUsage enforces contract: only known vendors/windows, finite non-negative numbers.
// Returns empty (non-nil) slice on no valid rows.
func sanitizePoolUsage(in []poolUsageWindow) []poolUsageWindow {
	out := make([]poolUsageWindow, 0, len(in))
	for _, w := range in {
		if w.Vendor != "Codex" && w.Vendor != "CommandCode" {
			continue
		}
		if w.Window != "5h" && w.Window != "weekly" && w.Window != "monthly" {
			continue
		}
		if math.IsNaN(w.Used) || math.IsInf(w.Used, 0) || w.Used < 0 {
			continue
		}
		if math.IsNaN(w.Capacity) || math.IsInf(w.Capacity, 0) || w.Capacity < 0 {
			continue
		}
		if math.IsNaN(w.TightestRemaining) || math.IsInf(w.TightestRemaining, 0) {
			continue
		}
		if w.Reported < 0 {
			w.Reported = 0
		}
		if w.Accounts < 0 {
			w.Accounts = 0
		}
		out = append(out, w)
	}
	return out
}

func (s *Server) handlePoolUsage(c *gin.Context) {
	st := s.getPoolUsageState()
	if st == nil || st.collectFn == nil {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"windows": []poolUsageWindow{}})
		return
	}
	// Fast path: fresh cache
	st.mu.Lock()
	if st.entry != nil && st.now().Sub(st.entry.at) < st.ttl {
		cached := st.entry.windows
		st.mu.Unlock()
		c.Header("Cache-Control", "no-store")
		// copy to avoid alias mutation
		cp := make([]poolUsageWindow, len(cached))
		copy(cp, cached)
		c.JSON(http.StatusOK, gin.H{"windows": cp})
		return
	}
	st.mu.Unlock()

	// Collect with deadline, single-flight via mutex held during collect.
	// Re-check cache after acquiring lock (another request may have filled it).
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.entry != nil && st.now().Sub(st.entry.at) < st.ttl {
		cp := make([]poolUsageWindow, len(st.entry.windows))
		copy(cp, st.entry.windows)
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"windows": cp})
		return
	}
	var auths []*coreauth.Auth
	if s.handlers != nil && s.handlers.AuthManager != nil {
		auths = s.handlers.AuthManager.List()
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), st.deadline)
	defer cancel()
	raw := st.collectFn(ctx, auths)
	windows := sanitizePoolUsage(raw)
	st.entry = &poolUsageCacheEntry{windows: windows, at: st.now()}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"windows": windows})
}

// registerPoolUsageRoute uses the dedicated loopback and strict client guards,
// not the ordinary inference middleware's unauthenticated fallback.
func (s *Server) registerPoolUsageRoute(v1 *gin.RouterGroup) {
	if v1 == nil || s == nil {
		return
	}
	v1.GET(poolUsagePath, loopbackOnlyMiddleware(), strictClientAuthMiddleware(s.accessManager), s.handlePoolUsage)
}
