package management

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

const trustedSecret = "test-secret"

func trustedNetworksHandler(t *testing.T, networks []string, secret string) *Handler {
	t.Helper()
	cfg := &config.Config{}
	cfg.RemoteManagement.TrustedNetworks = networks
	cfg.RemoteManagement.AllowRemote = true
	h := NewHandler(cfg, "", nil)
	h.envSecret = secret
	return h
}

func trustedNetworksRouter(h *Handler, trustedProxies []string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	if errProxies := router.SetTrustedProxies(trustedProxies); errProxies != nil {
		panic(errProxies)
	}
	router.GET("/v0/management/ping", h.Middleware(), func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	return router
}

func trustedNetworksRequest(router *gin.Engine, remoteAddr, xff, key string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v0/management/ping", nil)
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	router.ServeHTTP(rec, req)
	return rec
}

func TestMiddlewareTrustedNetworksSkipKey(t *testing.T) {
	networks := []string{"127.0.0.1/32", "::1/128", "100.64.0.0/10", "fd7a:115c:a1e0::/48"}
	router := trustedNetworksRouter(trustedNetworksHandler(t, networks, trustedSecret), nil)

	for _, remote := range []string{"127.0.0.1:1", "[::1]:1", "100.85.135.98:1", "[fd7a:115c:a1e0::1]:1"} {
		if rec := trustedNetworksRequest(router, remote, "", ""); rec.Code != http.StatusOK {
			t.Errorf("trusted %s without key: status = %d, want 200; body=%s", remote, rec.Code, rec.Body.String())
		}
	}
	for _, remote := range []string{"203.0.113.9:1", "100.128.0.1:1", "[2001:db8::1]:1", "[fd7a:115c:a1e1::1]:1"} {
		if rec := trustedNetworksRequest(router, remote, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("untrusted %s without key: status = %d, want 401", remote, rec.Code)
		}
	}
}

func TestMiddlewareTrustedNetworksUntrustedStillNeedsKey(t *testing.T) {
	h := trustedNetworksHandler(t, []string{"100.64.0.0/10"}, trustedSecret)
	router := trustedNetworksRouter(h, nil)

	if rec := trustedNetworksRequest(router, "203.0.113.9:1", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("untrusted without key: status = %d, want 401", rec.Code)
	}
	if rec := trustedNetworksRequest(router, "203.0.113.9:1", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("untrusted wrong key: status = %d, want 401", rec.Code)
	}
	if rec := trustedNetworksRequest(router, "203.0.113.9:1", "", trustedSecret); rec.Code != http.StatusOK {
		t.Fatalf("untrusted correct key: status = %d, want 200", rec.Code)
	}
}

func TestMiddlewareTrustedNetworksIgnoreAllowRemoteAndMissingSecret(t *testing.T) {
	h := trustedNetworksHandler(t, []string{"100.64.0.0/10"}, "")
	h.cfg.RemoteManagement.AllowRemote = false
	router := trustedNetworksRouter(h, nil)

	if rec := trustedNetworksRequest(router, "100.85.135.98:1", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("trusted remote, allow-remote=false, no secret: status = %d, want 200", rec.Code)
	}
	if rec := trustedNetworksRequest(router, "203.0.113.9:1", "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted remote, allow-remote=false: status = %d, want 403", rec.Code)
	}
}

func TestMiddlewareTrustedNetworksViaTrustedProxyForwardedFor(t *testing.T) {
	h := trustedNetworksHandler(t, []string{"100.64.0.0/10"}, trustedSecret)

	t.Run("proxy trusted", func(t *testing.T) {
		router := trustedNetworksRouter(h, []string{"127.0.0.1", "::1"})
		if rec := trustedNetworksRequest(router, "127.0.0.1:1", "100.85.135.98", ""); rec.Code != http.StatusOK {
			t.Fatalf("tailnet client behind trusted proxy: status = %d, want 200", rec.Code)
		}
		if rec := trustedNetworksRequest(router, "127.0.0.1:1", "203.0.113.9", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("public client behind trusted proxy: status = %d, want 401", rec.Code)
		}
	})

	t.Run("proxy not trusted", func(t *testing.T) {
		router := trustedNetworksRouter(h, nil)
		if rec := trustedNetworksRequest(router, "203.0.113.9:1", "100.85.135.98", ""); rec.Code == http.StatusOK {
			t.Fatal("forwarded-for from an untrusted proxy granted access")
		}
		if rec := trustedNetworksRequest(router, "127.0.0.1:1", "100.85.135.98", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("local proxy not in trusted-proxies: status = %d, want 401", rec.Code)
		}
	})
}

func TestMiddlewareTrustedNetworksEmptyListKeepsKeyRequired(t *testing.T) {
	router := trustedNetworksRouter(trustedNetworksHandler(t, nil, trustedSecret), []string{"127.0.0.1"})

	if rec := trustedNetworksRequest(router, "127.0.0.1:1", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("loopback without key: status = %d, want 401", rec.Code)
	}
	if rec := trustedNetworksRequest(router, "127.0.0.1:1", "100.85.135.98", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("tailnet via proxy without key: status = %d, want 401", rec.Code)
	}
	if rec := trustedNetworksRequest(router, "127.0.0.1:1", "", trustedSecret); rec.Code != http.StatusOK {
		t.Fatalf("loopback with key: status = %d, want 200", rec.Code)
	}
}

func TestMiddlewareTrustedNetworksInvalidEntryGrantsNothing(t *testing.T) {
	if _, errParse := config.ParseConfigBytes([]byte("management:\n  trusted-networks: [\"127.0.0.1\", \"bogus\"]\n")); errParse == nil {
		t.Fatal("ParseConfigBytes accepted an invalid trusted network")
	}

	// A config that bypassed parsing must still fail closed, including its valid entries.
	h := trustedNetworksHandler(t, []string{"127.0.0.1", "bogus", "100.64.0.0/10"}, trustedSecret)
	router := trustedNetworksRouter(h, nil)
	for _, remote := range []string{"127.0.0.1:1", "100.85.135.98:1"} {
		if rec := trustedNetworksRequest(router, remote, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s with invalid trusted-networks: status = %d, want 401", remote, rec.Code)
		}
	}
}

func TestMiddlewareTrustedNetworksBypassesFailedAttemptBan(t *testing.T) {
	h := trustedNetworksHandler(t, []string{"100.64.0.0/10"}, trustedSecret)
	router := trustedNetworksRouter(h, nil)

	for i := 0; i < 5; i++ {
		trustedNetworksRequest(router, "203.0.113.9:1", "", "wrong")
	}
	if rec := trustedNetworksRequest(router, "203.0.113.9:1", "", trustedSecret); rec.Code != http.StatusForbidden {
		t.Fatalf("banned address with correct key: status = %d, want 403", rec.Code)
	}
	if rec := trustedNetworksRequest(router, "100.85.135.98:1", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("trusted client while another address is banned: status = %d, want 200", rec.Code)
	}

	for i := 0; i < 10; i++ {
		if rec := trustedNetworksRequest(router, "100.85.135.99:1", "", "wrong"); rec.Code != http.StatusOK {
			t.Fatalf("trusted client with a wrong key #%d: status = %d, want 200", i+1, rec.Code)
		}
	}
	h.attemptsMu.Lock()
	_, tracked := h.failedAttempts["100.85.135.99"]
	h.attemptsMu.Unlock()
	if tracked {
		t.Fatal("trusted client was counted in the failed-attempt table")
	}
}

func TestMiddlewareTrustedNetworksFollowsConfigReload(t *testing.T) {
	h := trustedNetworksHandler(t, nil, trustedSecret)
	router := trustedNetworksRouter(h, nil)
	if rec := trustedNetworksRequest(router, "100.85.135.98:1", "", ""); rec.Code == http.StatusOK {
		t.Fatal("access granted with an empty list")
	}

	next := &config.Config{}
	next.RemoteManagement.TrustedNetworks = []string{"100.85.135.98"}
	h.SetConfig(next)
	if rec := trustedNetworksRequest(router, "100.85.135.98:1", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("bare IP after reload: status = %d, want 200", rec.Code)
	}
	if rec := trustedNetworksRequest(router, "100.85.135.99:1", "", ""); rec.Code == http.StatusOK {
		t.Fatal("bare IP entry trusted a neighbouring address")
	}

	h.SetConfig(&config.Config{})
	if rec := trustedNetworksRequest(router, "100.85.135.98:1", "", ""); rec.Code == http.StatusOK {
		t.Fatal("access kept after the list was removed")
	}
}

func TestMiddlewareTrustedNetworksAppliedByConfigV8Update(t *testing.T) {
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if errWrite := os.WriteFile(path, []byte("config-version: 8\nmanagement:\n  secret-key: "+trustedSecret+"\n"), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	cfg, errLoad := config.LoadConfig(path)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	h := NewHandler(cfg, path, nil)
	router := gin.New()
	v8 := router.Group("/v8/management", h.Middleware())
	v8.GET("/config/*path", h.ConfigV8)
	v8.PUT("/config/*path", h.ConfigV8)

	do := func(method, url, remote, key, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.RemoteAddr = remote
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		router.ServeHTTP(rec, req)
		return rec
	}

	if rec := do(http.MethodPut, "/v8/management/config/management/trusted-networks", "127.0.0.1:1", trustedSecret, `["100.64.0.0/10"]`); rec.Code != http.StatusOK {
		t.Fatalf("PUT trusted-networks status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/v8/management/config/management/trusted-networks", "100.85.135.98:1", "", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "100.64.0.0/10") {
		t.Fatalf("GET trusted-networks from tailnet status = %d body=%s, want 200 with the list", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/v8/management/config/management/trusted-networks", "203.0.113.9:1", "", ""); rec.Code == http.StatusOK {
		t.Fatal("untrusted address read the config without a key")
	}
	if rec := do(http.MethodPut, "/v8/management/config/management/trusted-networks", "100.85.135.98:1", "", `["not-a-cidr"]`); rec.Code == http.StatusOK {
		t.Fatalf("PUT invalid trusted-networks status = %d, want rejection", rec.Code)
	}
}
