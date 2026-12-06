package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

const (
	codexUsageURL               = "https://chatgpt.com/backend-api/wham/usage"
	codexUsageUserAgent         = "codex-tui/0.149.1 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.149.1)"
	quotaHistoryStartDelay      = 15 * time.Second
	quotaHistoryRefreshWait     = 20 * time.Second
	quotaHistoryMaxErrorLength  = 200
	quotaHistoryStoreFileName   = "quota-history.db"
	quotaHistoryProviderClaude  = "claude"
	quotaHistoryProviderCodex   = "codex"
	quotaHistoryErrNotReadyText = "access token missing or expired"
)

// QuotaAccount is one credential the recorder samples.
type QuotaAccount struct {
	ID        string
	Provider  string
	Label     string
	Disabled  bool
	LastError string
}

// QuotaHistory is what the management API serves.
type QuotaHistory struct {
	Now             time.Time
	IntervalSeconds int64
	Accounts        []QuotaAccount
	Samples         []QuotaSample
}

// QuotaHistoryRecorder samples every Claude and Codex account's quota on a
// schedule and keeps the history in a time-ordered bbolt file.
type QuotaHistoryRecorder struct {
	manager    *Manager
	dbPath     string
	claudeURL  string
	codexURL   string
	now        func() time.Time
	settings   func() internalconfig.QuotaHistoryConfig
	startDelay time.Duration

	mu      sync.Mutex
	ctx     context.Context
	store   *quotaHistoryDB
	retryAt map[string]time.Time
	lastErr map[string]string
	running chan struct{}
}

// QuotaHistoryStorePath returns where the recorder keeps its history: next to the KV
// store file, so it follows the same data directory.
func QuotaHistoryStorePath(cfg *internalconfig.Config) string {
	return filepath.Join(filepath.Dir(cfg.EffectiveKVStorePath()), quotaHistoryStoreFileName)
}

// QuotaHistoryOptions configures a recorder. Only StorePath is required; the
// rest default to the real endpoints, the wall clock and a short start delay.
type QuotaHistoryOptions struct {
	StorePath  string
	ClaudeURL  string
	CodexURL   string
	Now        func() time.Time
	StartDelay time.Duration
}

func newQuotaHistoryRecorder(m *Manager, opts QuotaHistoryOptions) *QuotaHistoryRecorder {
	r := &QuotaHistoryRecorder{
		manager:   m,
		dbPath:    opts.StorePath,
		claudeURL: claudeUsageURL,
		codexURL:  codexUsageURL,
		now:       time.Now,
		settings: func() internalconfig.QuotaHistoryConfig {
			if cfg := m.runtimeConfigSnapshot(); cfg != nil {
				return cfg.QuotaHistory
			}
			return internalconfig.QuotaHistoryConfig{}
		},
		startDelay: quotaHistoryStartDelay,
		ctx:        context.Background(),
		retryAt:    make(map[string]time.Time),
		lastErr:    make(map[string]string),
	}
	if opts.ClaudeURL != "" {
		r.claudeURL = opts.ClaudeURL
	}
	if opts.CodexURL != "" {
		r.codexURL = opts.CodexURL
	}
	if opts.Now != nil {
		r.now = opts.Now
	}
	if opts.StartDelay > 0 {
		r.startDelay = opts.StartDelay
	}
	return r
}

// QuotaHistory returns the running recorder, or nil before StartQuotaHistory.
func (m *Manager) QuotaHistory() *QuotaHistoryRecorder {
	if m == nil {
		return nil
	}
	return m.quotaHistory.Load()
}

// StartQuotaHistory starts the recorder in the background and returns at once.
// It stops, and closes its store, when ctx is cancelled. The recorder's
// settings are re-read every pass, so enabling, the interval and the
// retention follow config reloads.
func (m *Manager) StartQuotaHistory(ctx context.Context, opts QuotaHistoryOptions) *QuotaHistoryRecorder {
	r := newQuotaHistoryRecorder(m, opts)
	r.start(ctx)
	return r
}

func (r *QuotaHistoryRecorder) start(ctx context.Context) {
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()
	r.manager.quotaHistory.Store(r)
	go r.run(ctx)
}

func (r *QuotaHistoryRecorder) run(ctx context.Context) {
	defer r.closeStore()
	timer := time.NewTimer(r.startDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if r.settings().IsEnabled() {
			r.runPass(ctx)
		}
		timer.Reset(r.settings().EffectiveInterval())
	}
}

func (r *QuotaHistoryRecorder) closeStore() {
	r.mu.Lock()
	store := r.store
	r.store = nil
	r.mu.Unlock()
	if store != nil {
		if err := store.Close(); err != nil {
			log.Warnf("quota history: close store: %v", err)
		}
	}
}

// openStore opens the history file on first use. A disabled recorder does not
// create the file, but still reads one that exists.
func (r *QuotaHistoryRecorder) openStore() (*quotaHistoryDB, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store != nil {
		return r.store, nil
	}
	if !r.settings().IsEnabled() {
		if _, err := os.Stat(r.dbPath); err != nil {
			return nil, nil
		}
	}
	store, err := openQuotaHistoryDB(r.dbPath)
	if err != nil {
		return nil, err
	}
	r.store = store
	return store, nil
}

// Refresh runs one pass now, or joins the pass already running, and waits for
// it up to wait. The pass keeps going if the wait ends first.
func (r *QuotaHistoryRecorder) Refresh(ctx context.Context, wait time.Duration) {
	if !r.settings().IsEnabled() {
		return
	}
	done := r.startPass()
	select {
	case <-done:
	case <-time.After(wait):
	case <-ctx.Done():
	}
}

// RefreshWait is the longest the refresh endpoint waits for a pass.
const RefreshWait = quotaHistoryRefreshWait

func (r *QuotaHistoryRecorder) startPass() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running != nil {
		return r.running
	}
	done := make(chan struct{})
	r.running = done
	ctx := r.ctx
	go func() {
		defer func() {
			r.mu.Lock()
			r.running = nil
			r.mu.Unlock()
			close(done)
		}()
		r.runPass(ctx)
	}()
	return done
}

// runPass samples every enabled account once, then prunes past retention. One
// account failing never stops the others.
func (r *QuotaHistoryRecorder) runPass(ctx context.Context) {
	store, err := r.openStore()
	if err != nil || store == nil {
		log.Warnf("quota history: store unavailable: %v", err)
		return
	}
	at := r.now().UTC().Truncate(time.Second)
	var samples []QuotaSample
	for _, candidate := range r.manager.List() {
		if ctx.Err() != nil {
			return
		}
		provider, ok := quotaHistoryProvider(candidate)
		if !ok || candidate.Disabled || candidate.Status == StatusDisabled {
			continue
		}
		r.mu.Lock()
		held := r.now().Before(r.retryAt[candidate.ID])
		r.mu.Unlock()
		if held {
			continue
		}
		accountSamples, errSample := r.sampleAccount(ctx, candidate, provider, at)
		r.recordOutcome(candidate, errSample)
		samples = append(samples, accountSamples...)
	}
	if ctx.Err() != nil {
		return
	}
	if err = store.Append(samples); err != nil {
		log.Warnf("quota history: store samples: %v", err)
	}
	if _, err = store.Prune(r.now().Add(-r.settings().EffectiveRetention())); err != nil {
		log.Warnf("quota history: prune: %v", err)
	}
}

func (r *QuotaHistoryRecorder) recordOutcome(candidate *Auth, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil:
		delete(r.lastErr, candidate.ID)
		delete(r.retryAt, candidate.ID)
	case errors.Is(err, errClaudeTokenNotReady):
		// Auto-refresh renews the token, so the next pass retries without a delay.
		r.lastErr[candidate.ID] = quotaHistoryErrNotReadyText
	default:
		message := err.Error()
		if len(message) > quotaHistoryMaxErrorLength {
			message = message[:quotaHistoryMaxErrorLength]
		}
		r.lastErr[candidate.ID] = message
		r.retryAt[candidate.ID] = r.now().Add(claudeUsageFailureRetryDelay)
		log.Warnf("quota history: sample for %s failed: %v", claudeAuthLogName(candidate), err)
	}
}

func (r *QuotaHistoryRecorder) sampleAccount(ctx context.Context, candidate *Auth, provider string, at time.Time) ([]QuotaSample, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, claudeUsageFetchTimeout)
	defer cancel()
	if provider == quotaHistoryProviderClaude {
		body, err := r.manager.fetchUsage(fetchCtx, candidate, r.claudeURL, http.Header{
			"Anthropic-Beta": {"oauth-2025-04-20"},
		})
		if err != nil {
			return nil, err
		}
		return parseClaudeQuotaSamples(body, at, candidate.ID)
	}
	header := http.Header{
		"Content-Type": {"application/json"},
		"User-Agent":   {codexUsageUserAgent},
	}
	if accountID, ok := candidate.Metadata["account_id"].(string); ok && strings.TrimSpace(accountID) != "" {
		header.Set("Chatgpt-Account-Id", strings.TrimSpace(accountID))
	}
	body, err := r.manager.fetchUsage(fetchCtx, candidate, r.codexURL, header)
	if err != nil {
		return nil, err
	}
	return parseCodexQuotaSamples(body, at, candidate.ID)
}

// quotaHistoryProvider reports which usage endpoint serves a credential. API
// key credentials have no subscription quota.
func quotaHistoryProvider(candidate *Auth) (string, bool) {
	if candidate == nil || candidate.AuthKind() == AuthKindAPIKey {
		return "", false
	}
	switch provider := strings.ToLower(strings.TrimSpace(candidate.Provider)); provider {
	case quotaHistoryProviderClaude, quotaHistoryProviderCodex:
		return provider, true
	default:
		return "", false
	}
}

// quotaAccountLabel prefers the email's local part, then the credential file
// name without its extension.
func quotaAccountLabel(candidate *Auth) string {
	if _, email := candidate.AccountInfo(); email != "" {
		if local, _, found := strings.Cut(email, "@"); found && local != "" {
			return local
		}
		return email
	}
	if name := strings.TrimSpace(candidate.FileName); name != "" {
		base := filepath.Base(name)
		return strings.TrimSuffix(base, filepath.Ext(base))
	}
	return candidate.ID
}

// Snapshot returns the accounts and the samples at or after since. A zero
// since means the whole retention window.
func (r *QuotaHistoryRecorder) Snapshot(since time.Time) (QuotaHistory, error) {
	now := r.now().UTC().Truncate(time.Second)
	settings := r.settings()
	if since.IsZero() {
		since = now.Add(-settings.EffectiveRetention())
	}
	history := QuotaHistory{
		Now:             now,
		IntervalSeconds: int64(settings.EffectiveInterval() / time.Second),
		Accounts:        []QuotaAccount{},
		Samples:         []QuotaSample{},
	}
	r.mu.Lock()
	for _, candidate := range r.manager.List() {
		provider, ok := quotaHistoryProvider(candidate)
		if !ok {
			continue
		}
		history.Accounts = append(history.Accounts, QuotaAccount{
			ID:        candidate.ID,
			Provider:  provider,
			Label:     quotaAccountLabel(candidate),
			Disabled:  candidate.Disabled || candidate.Status == StatusDisabled,
			LastError: r.lastErr[candidate.ID],
		})
	}
	r.mu.Unlock()
	sort.Slice(history.Accounts, func(i, j int) bool {
		a, b := history.Accounts[i], history.Accounts[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		if a.Label != b.Label {
			return a.Label < b.Label
		}
		return a.ID < b.ID
	})
	store, err := r.openStore()
	if err != nil {
		return history, fmt.Errorf("quota history store: %w", err)
	}
	if store == nil {
		return history, nil
	}
	samples, err := store.Since(since.UTC())
	if err != nil {
		return history, fmt.Errorf("read quota history: %w", err)
	}
	history.Samples = samples
	return history, nil
}
