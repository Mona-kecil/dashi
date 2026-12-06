package config

import (
	"fmt"
	"strings"
	"time"
)

const (
	// DefaultQuotaHistoryInterval is how often every account's quota is sampled.
	DefaultQuotaHistoryInterval = 10 * time.Minute
	// DefaultQuotaHistoryRetention is how long samples are kept.
	DefaultQuotaHistoryRetention = 14 * 24 * time.Hour
	// MinQuotaHistoryInterval keeps the recorder from hammering usage endpoints.
	MinQuotaHistoryInterval = time.Minute
)

// QuotaHistoryConfig controls the recorder that samples every Claude and Codex
// account's quota on a schedule (observability.quota-history).
type QuotaHistoryConfig struct {
	// Enabled defaults to true; a pointer keeps an explicit false from being
	// pruned as a zero value when the config is saved.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Interval is the sampling period (Go duration, minimum 1m, default 10m).
	Interval string `yaml:"interval,omitempty" json:"interval,omitempty"`
	// Retention is how long samples are kept (Go duration, default 336h).
	Retention string `yaml:"retention,omitempty" json:"retention,omitempty"`
}

func parseQuotaHistoryDuration(field, raw string, fallback, min time.Duration) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("observability.quota-history.%s %q is invalid: %w", field, trimmed, err)
	}
	if parsed < min {
		return 0, fmt.Errorf("observability.quota-history.%s must be at least %s", field, min)
	}
	return parsed, nil
}

// Validate rejects unparsable durations and a retention shorter than the interval.
func (c QuotaHistoryConfig) Validate() error {
	interval, err := parseQuotaHistoryDuration("interval", c.Interval, DefaultQuotaHistoryInterval, MinQuotaHistoryInterval)
	if err != nil {
		return err
	}
	retention, err := parseQuotaHistoryDuration("retention", c.Retention, DefaultQuotaHistoryRetention, MinQuotaHistoryInterval)
	if err != nil {
		return err
	}
	if retention < interval {
		return fmt.Errorf("observability.quota-history.retention must be at least the interval")
	}
	return nil
}

// IsEnabled reports whether the recorder runs; it is on unless set to false.
func (c QuotaHistoryConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// EffectiveInterval returns the sampling period, or the default when unset or invalid.
func (c QuotaHistoryConfig) EffectiveInterval() time.Duration {
	if d, err := parseQuotaHistoryDuration("interval", c.Interval, DefaultQuotaHistoryInterval, MinQuotaHistoryInterval); err == nil {
		return d
	}
	return DefaultQuotaHistoryInterval
}

// EffectiveRetention returns the retention window, or the default when unset or invalid.
func (c QuotaHistoryConfig) EffectiveRetention() time.Duration {
	if d, err := parseQuotaHistoryDuration("retention", c.Retention, DefaultQuotaHistoryRetention, MinQuotaHistoryInterval); err == nil {
		return d
	}
	return DefaultQuotaHistoryRetention
}
