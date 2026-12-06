package managementv8

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

type quotaHistoryAccountBody struct {
	ID        string  `json:"id"`
	Provider  string  `json:"provider"`
	Label     string  `json:"label"`
	Disabled  bool    `json:"disabled"`
	LastError *string `json:"last_error"`
}

type quotaHistorySampleBody struct {
	At            time.Time  `json:"at"`
	Account       string     `json:"account"`
	Window        string     `json:"window"`
	UsedPercent   float64    `json:"used_percent"`
	ResetsAt      *time.Time `json:"resets_at,omitempty"`
	WindowSeconds int64      `json:"window_seconds"`
}

type quotaHistoryBody struct {
	Now             time.Time                 `json:"now"`
	IntervalSeconds int64                     `json:"interval_seconds"`
	Accounts        []quotaHistoryAccountBody `json:"accounts"`
	Samples         []quotaHistorySampleBody  `json:"samples"`
}

func newQuotaHistoryBody(history coreauth.QuotaHistory) quotaHistoryBody {
	body := quotaHistoryBody{
		Now:             history.Now,
		IntervalSeconds: history.IntervalSeconds,
		Accounts:        make([]quotaHistoryAccountBody, 0, len(history.Accounts)),
		Samples:         make([]quotaHistorySampleBody, 0, len(history.Samples)),
	}
	for _, account := range history.Accounts {
		item := quotaHistoryAccountBody{ID: account.ID, Provider: account.Provider, Label: account.Label, Disabled: account.Disabled}
		if account.LastError != "" {
			message := account.LastError
			item.LastError = &message
		}
		body.Accounts = append(body.Accounts, item)
	}
	for _, sample := range history.Samples {
		item := quotaHistorySampleBody{
			At: sample.At, Account: sample.AccountID, Window: string(sample.Window),
			UsedPercent: sample.UsedPercent, WindowSeconds: sample.WindowSeconds,
		}
		if !sample.ResetsAt.IsZero() {
			resetsAt := sample.ResetsAt
			item.ResetsAt = &resetsAt
		}
		body.Samples = append(body.Samples, item)
	}
	return body
}

func (h *Handler) quotaHistoryRecorder(c *gin.Context) *coreauth.QuotaHistoryRecorder {
	if h != nil && h.authManager != nil {
		if recorder := h.authManager.QuotaHistory(); recorder != nil {
			return recorder
		}
	}
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": "quota history unavailable"})
	return nil
}

func (h *Handler) writeQuotaHistory(c *gin.Context, recorder *coreauth.QuotaHistoryRecorder, since time.Time) {
	history, err := recorder.Snapshot(since)
	if err != nil {
		log.Warnf("quota history: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "quota history store unavailable"})
		return
	}
	c.JSON(http.StatusOK, newQuotaHistoryBody(history))
}

// GetQuotaHistory serves every Claude and Codex account and the recorded quota
// samples since the optional RFC3339 "since" query (default: the retention window).
func (h *Handler) GetQuotaHistory(c *gin.Context) {
	recorder := h.quotaHistoryRecorder(c)
	if recorder == nil {
		return
	}
	var since time.Time
	if raw := strings.TrimSpace(c.Query("since")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "since must be an RFC3339 timestamp"})
			return
		}
		since = parsed
	}
	h.writeQuotaHistory(c, recorder, since)
}

// RefreshQuotaHistory runs one sampling pass, waits for it for at most
// coreauth.RefreshWait, and serves the full history.
func (h *Handler) RefreshQuotaHistory(c *gin.Context) {
	recorder := h.quotaHistoryRecorder(c)
	if recorder == nil {
		return
	}
	recorder.Refresh(c.Request.Context(), coreauth.RefreshWait)
	h.writeQuotaHistory(c, recorder, time.Time{})
}
