package auth

import (
	"fmt"
	"math"
	"time"

	"github.com/MoeForge/moego/json"
)

// QuotaWindow names which limit a sample measures.
type QuotaWindow string

const (
	// QuotaWindowSession is the short rolling window (5 hours).
	QuotaWindowSession QuotaWindow = "session"
	// QuotaWindowWeekly is the 7 day window.
	QuotaWindowWeekly QuotaWindow = "weekly"
)

const (
	claudeSessionWindowSeconds int64 = 5 * 60 * 60
	claudeWeeklyWindowSeconds  int64 = 7 * 24 * 60 * 60
	codexSessionMaxSeconds     int64 = 6 * 60 * 60
	codexWeeklyMinSeconds      int64 = 6 * 24 * 60 * 60
)

// QuotaSample is one account's usage of one window at one moment.
type QuotaSample struct {
	At        time.Time   `json:"at"`
	AccountID string      `json:"account"`
	Provider  string      `json:"provider"`
	Window    QuotaWindow `json:"window"`
	// UsedPercent is 0..100.
	UsedPercent float64 `json:"used_percent"`
	// ResetsAt is the zero time when the provider did not say.
	ResetsAt      time.Time `json:"resets_at"`
	WindowSeconds int64     `json:"window_seconds"`
}

type claudeQuotaWindow struct {
	Utilization        *float64 `json:"utilization"`
	UtilizationPrecise *float64 `json:"utilization_precise"`
	ResetsAt           *string  `json:"resets_at"`
}

// parseClaudeQuotaSamples reads the Claude usage body. A missing or null
// window, or one without a utilization, yields no sample. Per-model weekly
// sub-limits are ignored.
func parseClaudeQuotaSamples(body []byte, at time.Time, accountID string) ([]QuotaSample, error) {
	var usage struct {
		FiveHour *claudeQuotaWindow `json:"five_hour"`
		SevenDay *claudeQuotaWindow `json:"seven_day"`
	}
	if err := json.Unmarshal(body, &usage); err != nil {
		return nil, fmt.Errorf("decode claude usage: %w", err)
	}
	var samples []QuotaSample
	for _, w := range []struct {
		window  QuotaWindow
		seconds int64
		usage   *claudeQuotaWindow
	}{
		{QuotaWindowSession, claudeSessionWindowSeconds, usage.FiveHour},
		{QuotaWindowWeekly, claudeWeeklyWindowSeconds, usage.SevenDay},
	} {
		if w.usage == nil {
			continue
		}
		percent := w.usage.UtilizationPrecise
		if percent == nil {
			percent = w.usage.Utilization
		}
		if percent == nil {
			continue
		}
		sample := QuotaSample{
			At: at, AccountID: accountID, Provider: "claude", Window: w.window,
			UsedPercent: clampPercent(*percent), WindowSeconds: w.seconds,
		}
		if w.usage.ResetsAt != nil {
			if resetsAt, err := time.Parse(time.RFC3339, *w.usage.ResetsAt); err == nil {
				sample.ResetsAt = resetsAt.UTC().Truncate(time.Second)
			}
		}
		samples = append(samples, sample)
	}
	return samples, nil
}

type codexQuotaWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	LimitWindowSeconds *float64 `json:"limit_window_seconds"`
	ResetAt            *float64 `json:"reset_at"`
	ResetAfterSeconds  *float64 `json:"reset_after_seconds"`
}

// classifyCodexWindow maps a window length to a quota window; other lengths
// (for example a monthly team window) are skipped.
func classifyCodexWindow(seconds int64) (QuotaWindow, bool) {
	switch {
	case seconds <= 0:
		return "", false
	case seconds <= codexSessionMaxSeconds:
		return QuotaWindowSession, true
	case seconds >= codexWeeklyMinSeconds && seconds <= 8*24*60*60:
		return QuotaWindowWeekly, true
	default:
		return "", false
	}
}

// parseCodexQuotaSamples reads the Codex usage body, classifying each of the
// primary and secondary windows by its length.
func parseCodexQuotaSamples(body []byte, at time.Time, accountID string) ([]QuotaSample, error) {
	var usage struct {
		RateLimit *struct {
			Primary   *codexQuotaWindow `json:"primary_window"`
			Secondary *codexQuotaWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	if err := json.Unmarshal(body, &usage); err != nil {
		return nil, fmt.Errorf("decode codex usage: %w", err)
	}
	if usage.RateLimit == nil {
		return nil, nil
	}
	var samples []QuotaSample
	seen := make(map[QuotaWindow]bool, 2)
	for _, w := range []*codexQuotaWindow{usage.RateLimit.Primary, usage.RateLimit.Secondary} {
		if w == nil || w.UsedPercent == nil || w.LimitWindowSeconds == nil {
			continue
		}
		seconds := int64(*w.LimitWindowSeconds)
		window, ok := classifyCodexWindow(seconds)
		if !ok || seen[window] {
			continue
		}
		seen[window] = true
		sample := QuotaSample{
			At: at, AccountID: accountID, Provider: "codex", Window: window,
			UsedPercent: clampPercent(*w.UsedPercent), WindowSeconds: seconds,
		}
		switch {
		case w.ResetAt != nil && *w.ResetAt > 0:
			sample.ResetsAt = time.Unix(int64(*w.ResetAt), 0).UTC()
		case w.ResetAfterSeconds != nil && *w.ResetAfterSeconds >= 0:
			sample.ResetsAt = at.Add(time.Duration(*w.ResetAfterSeconds) * time.Second).UTC()
		}
		samples = append(samples, sample)
	}
	return samples, nil
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return math.Min(100, math.Max(0, v))
}
