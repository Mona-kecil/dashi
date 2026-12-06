package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

var quotaTestNow = time.Date(2026, 12, 6, 15, 10, 0, 0, time.UTC)

func TestParseClaudeQuotaSamples(t *testing.T) {
	at := quotaTestNow
	t.Run("both windows prefer the precise utilization", func(t *testing.T) {
		got, err := parseClaudeQuotaSamples([]byte(`{
			"five_hour":{"utilization":18.0,"resets_at":"2026-12-06T20:00:00.939185+00:00"},
			"seven_day":{"utilization":2.0,"utilization_precise":2.41,"resets_at":"2026-12-12T23:00:00.939210+00:00"},
			"seven_day_opus":{"utilization":50,"resets_at":"2026-12-12T23:00:00Z"}}`), at, "acct")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("samples = %+v, want session and weekly only", got)
		}
		session, weekly := got[0], got[1]
		if session.Window != QuotaWindowSession || session.UsedPercent != 18 || session.WindowSeconds != 18000 ||
			!session.ResetsAt.Equal(time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)) {
			t.Fatalf("session = %+v", session)
		}
		if weekly.Window != QuotaWindowWeekly || weekly.UsedPercent != 2.41 || weekly.WindowSeconds != 604800 ||
			weekly.AccountID != "acct" || weekly.Provider != "claude" || !weekly.At.Equal(at) {
			t.Fatalf("weekly = %+v", weekly)
		}
	})
	t.Run("missing and null windows give no sample", func(t *testing.T) {
		for _, body := range []string{`{}`, `{"five_hour":null,"seven_day":null}`, `{"seven_day":{"utilization":null,"resets_at":null}}`} {
			got, err := parseClaudeQuotaSamples([]byte(body), at, "acct")
			if err != nil || len(got) != 0 {
				t.Fatalf("%s: samples = %+v, err = %v", body, got, err)
			}
		}
	})
	t.Run("unstarted window keeps its percent with an unknown reset", func(t *testing.T) {
		got, err := parseClaudeQuotaSamples([]byte(`{"five_hour":{"utilization":0.0,"resets_at":null}}`), at, "acct")
		if err != nil || len(got) != 1 || !got[0].ResetsAt.IsZero() || got[0].UsedPercent != 0 {
			t.Fatalf("samples = %+v, err = %v", got, err)
		}
	})
	t.Run("percent is clamped", func(t *testing.T) {
		got, _ := parseClaudeQuotaSamples([]byte(`{"seven_day":{"utilization":104.2}}`), at, "acct")
		if len(got) != 1 || got[0].UsedPercent != 100 {
			t.Fatalf("samples = %+v", got)
		}
	})
	t.Run("malformed body is an error", func(t *testing.T) {
		if _, err := parseClaudeQuotaSamples([]byte(`<html>`), at, "acct"); err == nil {
			t.Fatal("want error")
		}
	})
}

func TestParseCodexQuotaSamples(t *testing.T) {
	at := quotaTestNow
	t.Run("weekly primary and null secondary", func(t *testing.T) {
		got, err := parseCodexQuotaSamples([]byte(`{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":12,"limit_window_seconds":604800,"reset_at":1796924168},"secondary_window":null}}`), at, "acct")
		if err != nil || len(got) != 1 {
			t.Fatalf("samples = %+v, err = %v", got, err)
		}
		if got[0].Window != QuotaWindowWeekly || got[0].UsedPercent != 12 || got[0].WindowSeconds != 604800 ||
			got[0].Provider != "codex" || !got[0].ResetsAt.Equal(time.Unix(1796924168, 0)) {
			t.Fatalf("sample = %+v", got[0])
		}
	})
	t.Run("windows are classified by length, not by name", func(t *testing.T) {
		got, err := parseCodexQuotaSamples([]byte(`{"rate_limit":{
			"primary_window":{"used_percent":30,"limit_window_seconds":604800,"reset_after_seconds":3600},
			"secondary_window":{"used_percent":5.5,"limit_window_seconds":18000,"reset_at":1796924168}}}`), at, "acct")
		if err != nil || len(got) != 2 {
			t.Fatalf("samples = %+v, err = %v", got, err)
		}
		if got[0].Window != QuotaWindowWeekly || !got[0].ResetsAt.Equal(at.Add(time.Hour)) {
			t.Fatalf("weekly = %+v", got[0])
		}
		if got[1].Window != QuotaWindowSession || got[1].UsedPercent != 5.5 {
			t.Fatalf("session = %+v", got[1])
		}
	})
	t.Run("other window lengths are skipped", func(t *testing.T) {
		got, err := parseCodexQuotaSamples([]byte(`{"rate_limit":{
			"primary_window":{"used_percent":1,"limit_window_seconds":2592000},
			"secondary_window":{"used_percent":1,"limit_window_seconds":86400}}}`), at, "acct")
		if err != nil || len(got) != 0 {
			t.Fatalf("samples = %+v, err = %v", got, err)
		}
	})
	t.Run("missing rate limit and missing windows give no sample", func(t *testing.T) {
		for _, body := range []string{`{}`, `{"rate_limit":null}`, `{"rate_limit":{"primary_window":null,"secondary_window":null}}`} {
			got, err := parseCodexQuotaSamples([]byte(body), at, "acct")
			if err != nil || len(got) != 0 {
				t.Fatalf("%s: samples = %+v, err = %v", body, got, err)
			}
		}
	})
}

func TestClassifyCodexWindow(t *testing.T) {
	for seconds, want := range map[int64]QuotaWindow{
		18000: QuotaWindowSession, 21600: QuotaWindowSession, 3600: QuotaWindowSession,
		518400: QuotaWindowWeekly, 604800: QuotaWindowWeekly,
		86400: "", 0: "", 2592000: "",
	} {
		got, ok := classifyCodexWindow(seconds)
		if got != want || ok != (want != "") {
			t.Fatalf("classifyCodexWindow(%d) = %q, %v; want %q", seconds, got, ok, want)
		}
	}
}

type usageFake struct {
	*httptest.Server
	hits    atomic.Int64
	mu      sync.Mutex
	headers []http.Header
}

func newUsageFake(t *testing.T, status int, body string) *usageFake {
	t.Helper()
	return newUsageFakeFunc(t, func(*http.Request) (int, string) { return status, body })
}

func newUsageFakeFunc(t *testing.T, respond func(*http.Request) (int, string)) *usageFake {
	t.Helper()
	fake := &usageFake{}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.hits.Add(1)
		fake.mu.Lock()
		fake.headers = append(fake.headers, r.Header.Clone())
		fake.mu.Unlock()
		status, body := respond(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(fake.Close)
	return fake
}

func (f *usageFake) lastHeader() http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.headers) == 0 {
		return http.Header{}
	}
	return f.headers[len(f.headers)-1]
}

const (
	fakeClaudeBody = `{"five_hour":{"utilization":18.0,"resets_at":"2026-12-06T20:00:00+00:00"},"seven_day":{"utilization":2.4,"resets_at":"2026-12-12T23:00:00+00:00"}}`
	fakeCodexBody  = `{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":12,"limit_window_seconds":604800,"reset_at":1796924168},"secondary_window":null}}`
)

func quotaTestAuth(id, provider, email string, expires time.Time) *Auth {
	metadata := map[string]any{
		"access_token": "token-" + id,
		"email":        email,
		"expired":      expires.Format(time.RFC3339),
	}
	if provider == "codex" {
		metadata["account_id"] = "chatgpt-" + id
	}
	return &Auth{ID: id, Provider: provider, FileName: id + ".json", Metadata: metadata}
}

type recorderRig struct {
	manager  *Manager
	recorder *QuotaHistoryRecorder
	clock    *atomic.Int64
}

func (r recorderRig) advance(d time.Duration) { r.clock.Add(int64(d)) }

func newRecorderRig(t *testing.T, claudeURL, codexURL string, auths ...*Auth) recorderRig {
	t.Helper()
	manager := NewManager(nil, &SoonestResetSelector{}, nil)
	for _, a := range auths {
		if _, err := manager.Register(WithSkipPersist(t.Context()), a); err != nil {
			t.Fatal(err)
		}
	}
	clock := &atomic.Int64{}
	clock.Store(quotaTestNow.UnixNano())
	recorder := newQuotaHistoryRecorder(manager, QuotaHistoryOptions{
		StorePath: filepath.Join(t.TempDir(), "quota-history.db"),
		ClaudeURL: claudeURL,
		CodexURL:  codexURL,
		Now:       func() time.Time { return time.Unix(0, clock.Load()).UTC() },
	})
	t.Cleanup(recorder.closeStore)
	return recorderRig{manager: manager, recorder: recorder, clock: clock}
}

func accountByID(t *testing.T, history QuotaHistory, id string) QuotaAccount {
	t.Helper()
	for _, account := range history.Accounts {
		if account.ID == id {
			return account
		}
	}
	t.Fatalf("account %s missing from %+v", id, history.Accounts)
	return QuotaAccount{}
}

func TestQuotaHistoryPassRecordsEveryAccountDespiteOneFailing(t *testing.T) {
	var failingHits atomic.Int64
	claude := newUsageFakeFunc(t, func(r *http.Request) (int, string) {
		if r.Header.Get("Authorization") == "Bearer token-claude-b" {
			failingHits.Add(1)
			return http.StatusInternalServerError, `{"error":"boom"}`
		}
		return http.StatusOK, fakeClaudeBody
	})
	codex := newUsageFake(t, http.StatusOK, fakeCodexBody)
	valid := quotaTestNow.Add(time.Hour)
	rig := newRecorderRig(t, claude.URL, codex.URL,
		quotaTestAuth("claude-a", "claude", "flowyourminds@gmail.com", valid),
		quotaTestAuth("claude-b", "claude", "secretz.main@gmail.com", valid),
		quotaTestAuth("codex-a", "codex", "flowyourminds@gmail.com", valid),
	)

	rig.recorder.runPass(t.Context())

	history, err := rig.recorder.Snapshot(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	perAccount := map[string]int{}
	for _, sample := range history.Samples {
		perAccount[sample.AccountID]++
		if !sample.At.Equal(quotaTestNow) {
			t.Fatalf("sample at %v, want the pass time %v", sample.At, quotaTestNow)
		}
	}
	if perAccount["claude-a"] != 2 || perAccount["codex-a"] != 1 || perAccount["claude-b"] != 0 {
		t.Fatalf("samples per account = %v", perAccount)
	}
	if got := accountByID(t, history, "claude-b").LastError; got == "" {
		t.Fatal("failing account should report last_error")
	}
	if got := accountByID(t, history, "claude-a").LastError; got != "" {
		t.Fatalf("healthy account last_error = %q", got)
	}
	if got := accountByID(t, history, "claude-a").Label; got != "flowyourminds" {
		t.Fatalf("label = %q, want the email local part", got)
	}
	header := codex.lastHeader()
	if header.Get("Authorization") != "Bearer token-codex-a" || header.Get("Chatgpt-Account-Id") != "chatgpt-codex-a" {
		t.Fatalf("codex request headers = %v", header)
	}
	if claude.lastHeader().Get("Anthropic-Beta") != "oauth-2025-04-20" ||
		!strings.HasPrefix(claude.lastHeader().Get("User-Agent"), "claude-cli/") {
		t.Fatalf("claude request headers = %v", claude.lastHeader())
	}

	// Backoff: the failing account is held for 15m, the others sample again.
	brokenHits := failingHits.Load()
	rig.advance(10 * time.Minute)
	rig.recorder.runPass(t.Context())
	if failingHits.Load() != brokenHits {
		t.Fatal("failing account was requested again inside its backoff")
	}
	rig.advance(10 * time.Minute)
	rig.recorder.runPass(t.Context())
	if failingHits.Load() == brokenHits {
		t.Fatal("failing account was never retried after its backoff")
	}
	history, _ = rig.recorder.Snapshot(time.Time{})
	perAccount = map[string]int{}
	for _, sample := range history.Samples {
		perAccount[sample.AccountID]++
	}
	if perAccount["claude-a"] != 6 || perAccount["codex-a"] != 3 {
		t.Fatalf("healthy accounts stopped sampling: %v", perAccount)
	}
}

func TestQuotaHistorySkipsExpiredTokenWithoutRequest(t *testing.T) {
	claude := newUsageFake(t, http.StatusOK, fakeClaudeBody)
	rig := newRecorderRig(t, claude.URL, "",
		quotaTestAuth("claude-old", "claude", "old@example.com", quotaTestNow.Add(-time.Hour)),
		quotaTestAuth("claude-new", "claude", "new@example.com", quotaTestNow.Add(time.Hour)),
	)
	rig.recorder.runPass(t.Context())
	if got := claude.hits.Load(); got != 1 {
		t.Fatalf("usage requests = %d, want 1 (the expired token must not be sent)", got)
	}
	history, err := rig.recorder.Snapshot(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := accountByID(t, history, "claude-old").LastError; got != quotaHistoryErrNotReadyText {
		t.Fatalf("expired account last_error = %q", got)
	}
	// An expired token is retried on the next pass instead of waiting out a backoff.
	rig.manager.mu.Lock()
	rig.manager.auths["claude-old"].Metadata["expired"] = quotaTestNow.Add(time.Hour).Format(time.RFC3339)
	rig.manager.mu.Unlock()
	rig.advance(time.Minute)
	rig.recorder.runPass(t.Context())
	history, _ = rig.recorder.Snapshot(time.Time{})
	if got := accountByID(t, history, "claude-old").LastError; got != "" {
		t.Fatalf("renewed account last_error = %q", got)
	}
}

func TestQuotaHistoryPrunesPastRetention(t *testing.T) {
	claude := newUsageFake(t, http.StatusOK, fakeClaudeBody)
	rig := newRecorderRig(t, claude.URL, "",
		quotaTestAuth("claude-a", "claude", "a@example.com", quotaTestNow.Add(1000*time.Hour)))
	rig.manager.SetConfig(&internalconfig.Config{QuotaHistory: internalconfig.QuotaHistoryConfig{Retention: "2h", Interval: "1m"}})

	rig.recorder.runPass(t.Context())
	rig.advance(time.Hour)
	rig.recorder.runPass(t.Context())
	rig.advance(90 * time.Minute) // first pass is now 150m old, second 90m old
	rig.recorder.runPass(t.Context())

	history, err := rig.recorder.Snapshot(quotaTestNow.Add(-10 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var oldest time.Time
	for _, sample := range history.Samples {
		if oldest.IsZero() || sample.At.Before(oldest) {
			oldest = sample.At
		}
	}
	if len(history.Samples) != 4 || !oldest.Equal(quotaTestNow.Add(time.Hour)) {
		t.Fatalf("samples = %d, oldest = %v; want the first pass pruned", len(history.Samples), oldest)
	}
}

func TestQuotaHistorySnapshotFiltersBySinceAndListsAccountsWithoutSamples(t *testing.T) {
	claude := newUsageFake(t, http.StatusOK, fakeClaudeBody)
	disabled := quotaTestAuth("claude-off", "claude", "", quotaTestNow.Add(time.Hour))
	disabled.Disabled = true
	disabled.FileName = "/data/claude-off-account.json"
	rig := newRecorderRig(t, claude.URL, "",
		quotaTestAuth("claude-a", "claude", "a@example.com", quotaTestNow.Add(100*time.Hour)),
		disabled,
		&Auth{ID: "gemini-a", Provider: "gemini"},
		&Auth{ID: "codex-key", Provider: "codex", Attributes: map[string]string{"api_key": "sk-x"}},
	)
	rig.recorder.runPass(t.Context())
	rig.advance(10 * time.Minute)
	rig.recorder.runPass(t.Context())

	all, err := rig.recorder.Snapshot(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Samples) != 4 || all.IntervalSeconds != 600 || !all.Now.Equal(quotaTestNow.Add(10*time.Minute)) {
		t.Fatalf("snapshot = %+v", all)
	}
	for i := 1; i < len(all.Samples); i++ {
		if all.Samples[i].At.Before(all.Samples[i-1].At) {
			t.Fatal("samples are not sorted by time ascending")
		}
	}
	recent, _ := rig.recorder.Snapshot(quotaTestNow.Add(time.Minute))
	if len(recent.Samples) != 2 {
		t.Fatalf("samples since = %d, want 2", len(recent.Samples))
	}
	if len(all.Accounts) != 2 {
		t.Fatalf("accounts = %+v, want the two claude credentials only", all.Accounts)
	}
	off := accountByID(t, all, "claude-off")
	if !off.Disabled || off.Label != "claude-off-account" || off.Provider != "claude" {
		t.Fatalf("disabled account = %+v", off)
	}
	if claude.hits.Load() != 2 {
		t.Fatalf("disabled account was sampled: %d requests", claude.hits.Load())
	}
}

func TestQuotaHistoryRefreshRunsOnePassAndWaits(t *testing.T) {
	claude := newUsageFake(t, http.StatusOK, fakeClaudeBody)
	rig := newRecorderRig(t, claude.URL, "",
		quotaTestAuth("claude-a", "claude", "a@example.com", quotaTestNow.Add(time.Hour)))
	rig.recorder.Refresh(t.Context(), 5*time.Second)
	history, err := rig.recorder.Snapshot(time.Time{})
	if err != nil || len(history.Samples) != 2 {
		t.Fatalf("after refresh: samples = %+v, err = %v", history.Samples, err)
	}
}

func TestQuotaHistoryRefreshJoinsARunningPass(t *testing.T) {
	release := make(chan struct{})
	var hits atomic.Int64
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		_, _ = w.Write([]byte(fakeClaudeBody))
	}))
	t.Cleanup(slow.Close)
	rig := newRecorderRig(t, slow.URL, "",
		quotaTestAuth("claude-a", "claude", "a@example.com", quotaTestNow.Add(time.Hour)))

	started := time.Now()
	rig.recorder.Refresh(t.Context(), 100*time.Millisecond)
	if time.Since(started) > 2*time.Second {
		t.Fatal("refresh ignored its wait cap")
	}
	done := make(chan struct{})
	go func() {
		rig.recorder.Refresh(t.Context(), 5*time.Second)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("second refresh never finished")
	}
	if hits.Load() != 1 {
		t.Fatalf("usage requests = %d, want one shared pass", hits.Load())
	}
}

func TestQuotaHistoryDisabledDoesNotSample(t *testing.T) {
	claude := newUsageFake(t, http.StatusOK, fakeClaudeBody)
	rig := newRecorderRig(t, claude.URL, "",
		quotaTestAuth("claude-a", "claude", "a@example.com", quotaTestNow.Add(time.Hour)))
	off := false
	rig.manager.SetConfig(&internalconfig.Config{QuotaHistory: internalconfig.QuotaHistoryConfig{Enabled: &off}})
	rig.recorder.Refresh(t.Context(), time.Second)
	history, err := rig.recorder.Snapshot(time.Time{})
	if err != nil || len(history.Samples) != 0 || claude.hits.Load() != 0 {
		t.Fatalf("disabled recorder sampled: samples=%d hits=%d err=%v", len(history.Samples), claude.hits.Load(), err)
	}
	if len(history.Accounts) != 1 {
		t.Fatalf("accounts = %+v", history.Accounts)
	}
}

func TestQuotaHistoryRunSamplesThenStopsOnCancel(t *testing.T) {
	claude := newUsageFake(t, http.StatusOK, fakeClaudeBody)
	manager := NewManager(nil, &SoonestResetSelector{}, nil)
	if _, err := manager.Register(WithSkipPersist(t.Context()), quotaTestAuth("claude-a", "claude", "a@example.com", time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	recorder := manager.StartQuotaHistory(ctx, QuotaHistoryOptions{
		StorePath: filepath.Join(t.TempDir(), "quota-history.db"), ClaudeURL: claude.URL, StartDelay: 10 * time.Millisecond,
	})
	if manager.QuotaHistory() != recorder {
		t.Fatal("manager does not expose the started recorder")
	}
	deadline := time.Now().Add(5 * time.Second)
	for claude.hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if claude.hits.Load() == 0 {
		t.Fatal("first pass never ran")
	}
	cancel()
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		recorder.mu.Lock()
		closed := recorder.store == nil
		recorder.mu.Unlock()
		if closed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("store still open after cancel")
}
