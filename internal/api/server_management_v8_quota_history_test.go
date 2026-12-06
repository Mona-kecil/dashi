package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/managementv8"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type quotaHistoryResponse struct {
	Now             string `json:"now"`
	IntervalSeconds int64  `json:"interval_seconds"`
	Accounts        []struct {
		ID        string  `json:"id"`
		Provider  string  `json:"provider"`
		Label     string  `json:"label"`
		Disabled  bool    `json:"disabled"`
		LastError *string `json:"last_error"`
	} `json:"accounts"`
	Samples []struct {
		At            string  `json:"at"`
		Account       string  `json:"account"`
		Window        string  `json:"window"`
		UsedPercent   float64 `json:"used_percent"`
		ResetsAt      *string `json:"resets_at"`
		WindowSeconds int64   `json:"window_seconds"`
	} `json:"samples"`
}

func newQuotaHistoryServer(t *testing.T, claudeURL string) (*Server, *coreauth.Manager) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("port: 8317\nremote-management: {secret-key: test-password}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	manager := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
	expires := time.Now().Add(time.Hour).Format(time.RFC3339)
	for _, a := range []*coreauth.Auth{
		{ID: "claude-a.json", FileName: "claude-a.json", Provider: "claude", Status: coreauth.StatusActive,
			Metadata: map[string]any{"access_token": "tok-a", "email": "flowyourminds@gmail.com", "expired": expires}},
		{ID: "claude-idle.json", FileName: "claude-idle-account.json", Provider: "claude", Status: coreauth.StatusActive, Disabled: true,
			Metadata: map[string]any{"access_token": "tok-b", "expired": expires}},
	} {
		if _, err = manager.Register(context.Background(), a); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	manager.StartQuotaHistory(ctx, coreauth.QuotaHistoryOptions{
		StorePath: filepath.Join(t.TempDir(), "quota-history.db"), ClaudeURL: claudeURL, StartDelay: time.Hour,
	})

	h := management.NewHandler(cfg, cfgPath, manager)
	h.SetLocalPassword("test-password")
	s := &Server{cfg: cfg, engine: gin.New(), mgmt: h, mgmtV8: managementv8.NewHandler(manager)}
	s.managementRoutesEnabled.Store(true)
	s.registerManagementRoutes()
	return s, manager
}

func quotaHistoryRequest(s *Server, method, target string, authorized bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	if authorized {
		req.Header.Set("Authorization", "Bearer test-password")
	}
	rec := httptest.NewRecorder()
	s.engine.ServeHTTP(rec, req)
	return rec
}

func TestManagementV8QuotaHistory(t *testing.T) {
	claude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":18.0,"resets_at":"2026-12-06T20:00:00.939185+00:00"},"seven_day":{"utilization":2.4,"resets_at":"2026-12-12T23:00:00.939210+00:00"}}`))
	}))
	t.Cleanup(claude.Close)
	s, _ := newQuotaHistoryServer(t, claude.URL)

	if rec := quotaHistoryRequest(s, http.MethodGet, "/v8/management/quota/history", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET status = %d, want 401", rec.Code)
	}

	rec := quotaHistoryRequest(s, http.MethodGet, "/v8/management/quota/history", true)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("GET status = %d, content-type = %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var empty quotaHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatal(err)
	}
	if len(empty.Samples) != 0 || len(empty.Accounts) != 2 || empty.IntervalSeconds != 600 {
		t.Fatalf("before any pass: %s", rec.Body.String())
	}
	if empty.Accounts[0].LastError != nil {
		t.Fatalf("last_error must be null before any failure: %s", rec.Body.String())
	}

	rec = quotaHistoryRequest(s, http.MethodPost, "/v8/management/quota/history/refresh", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d: %s", rec.Code, rec.Body.String())
	}
	t.Logf("refresh response: %s", rec.Body.String())
	var refreshed quotaHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &refreshed); err != nil {
		t.Fatal(err)
	}
	if len(refreshed.Samples) != 2 {
		t.Fatalf("refresh recorded %d samples, want 2 (session and weekly of the enabled account): %s", len(refreshed.Samples), rec.Body.String())
	}
	weekly := refreshed.Samples[1]
	if weekly.Account != "claude-a.json" || weekly.Window != "weekly" || weekly.UsedPercent != 2.4 ||
		weekly.WindowSeconds != 604800 || weekly.ResetsAt == nil || *weekly.ResetsAt != "2026-12-12T23:00:00Z" {
		t.Fatalf("weekly sample = %+v", weekly)
	}
	if refreshed.Accounts[0].Label != "claude-idle-account" || !refreshed.Accounts[0].Disabled || refreshed.Accounts[1].Label != "flowyourminds" {
		t.Fatalf("accounts = %+v", refreshed.Accounts)
	}

	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	rec = quotaHistoryRequest(s, http.MethodGet, "/v8/management/quota/history?since="+future, true)
	var filtered quotaHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("since GET: %d %v", rec.Code, err)
	}
	if len(filtered.Samples) != 0 || len(filtered.Accounts) != 2 {
		t.Fatalf("since in the future: %s", rec.Body.String())
	}
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	rec = quotaHistoryRequest(s, http.MethodGet, "/v8/management/quota/history?since="+past, true)
	var recent quotaHistoryResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &recent)
	if len(recent.Samples) != 2 {
		t.Fatalf("since an hour ago: %s", rec.Body.String())
	}
	if rec = quotaHistoryRequest(s, http.MethodGet, "/v8/management/quota/history?since=yesterday", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad since status = %d, want 400", rec.Code)
	}
}

func TestManagementV8QuotaHistoryUnavailableWithoutRecorder(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("port: 8317\nremote-management: {secret-key: test-password}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	manager := coreauth.NewManager(nil, &coreauth.FillFirstSelector{}, nil)
	h := management.NewHandler(cfg, cfgPath, manager)
	h.SetLocalPassword("test-password")
	s := &Server{cfg: cfg, engine: gin.New(), mgmt: h, mgmtV8: managementv8.NewHandler(manager)}
	s.managementRoutesEnabled.Store(true)
	s.registerManagementRoutes()
	if rec := quotaHistoryRequest(s, http.MethodGet, "/v8/management/quota/history", true); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}
