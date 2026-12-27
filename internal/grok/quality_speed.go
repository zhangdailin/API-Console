package grok

import (
	"context"
	"log/slog"
	"math"
	"os"
	"strconv"
	"time"

	"orchids-api/internal/audit"
	"orchids-api/internal/responses"
	"orchids-api/internal/store"
)

type qualitySpeedPolicy struct {
	soft, hard float64
	minMS      int64
	strict     bool
}
type qualityTiming struct {
	event   store.GrokQualityEvent
	scan    *qualityScan
	started time.Time
	route   string
}

func qualityDuration(key string, fallback time.Duration) time.Duration {
	d, err := time.ParseDuration(os.Getenv(key))
	if err != nil || d < time.Millisecond {
		return fallback
	}
	return d
}
func qualitySpeedConfig() qualitySpeedPolicy {
	threshold := func(key string, def float64) float64 {
		v, err := strconv.ParseFloat(os.Getenv(key), 64)
		if err != nil || !(v > 0) || math.IsInf(v, 0) {
			return def
		}
		return v
	}
	soft := threshold("GROK_QUALITY_SOFT_TPS", 500)
	hard := threshold("GROK_QUALITY_HARD_TPS", 1000)
	if hard <= soft {
		soft, hard = 500, 1000
	}
	return qualitySpeedPolicy{soft, hard, qualityDuration("GROK_QUALITY_MIN_WINDOW", time.Second).Milliseconds(), os.Getenv("GROK_QUALITY_SPEED_FAIL_CLOSED") == "1"}
}

func (p qualitySpeedPolicy) classify(output, reasoning, first, total int64) (string, float64, int64) {
	first = max(first, 0)
	if first >= total {
		return "", 0, 0
	}
	window := total - first
	// A very short post-reasoning tail may represent buffered reasoning.
	// The one-second correction is independent of the burst policy window.
	if reasoning > 0 && window < first && window < 1000 {
		window = total
	}
	if output <= 0 {
		return "", 0, window
	}
	tps := float64(output) * 1000 / float64(window)
	switch {
	case p.strict && window < p.minMS && tps >= p.soft:
		return "buffered_burst", tps, window
	case tps >= p.hard:
		return "hard_tps", tps, window
	case tps >= p.soft:
		return "soft_tps", tps, window
	default:
		return "", tps, window
	}
}

// Only the finally delivered stream qualifies for post-success speed checks.
func (h *Handler) scoreQualitySpeed(ctx context.Context, sess *chatAccountSession, result chatOutcome) {
	timing := sess.quality
	if timing.started.IsZero() || result.Err != nil || result.Finish == "error" || result.FirstToken.IsZero() || result.UsageSource != audit.UsageSourceUpstream || ctx.Err() != nil {
		return
	}
	output := int64(responses.InterfaceToInt(result.Usage["completion_tokens"]))
	if output <= 0 {
		return
	}
	details, _ := result.Usage["completion_tokens_details"].(map[string]any)
	reasoning := int64(responses.InterfaceToInt(details["reasoning_tokens"]))
	q := &h.quality
	event := timing.event
	event.Output, event.Reasoning = output, reasoning
	event.FirstMS = result.FirstToken.Sub(timing.started).Milliseconds()
	event.TotalMS = time.Since(timing.started).Milliseconds()
	reason, tps, window := q.speed.classify(output, reasoning, event.FirstMS, event.TotalMS)
	if window <= 0 {
		return
	}
	// A fail-open delivery of a held anomaly must not create a second hit.
	if event.AccountID != 0 && (timing.scan == nil || timing.scan.verdict == "") {
		h.saveQualityEvent(ctx, event)
	}
	if output < 8 {
		return
	}
	q.mu.Lock()
	if q.accounts[sess.acc.ID] == nil {
		q.accounts[sess.acc.ID] = &qualityStats{}
	}
	if q.exits[timing.route] == nil {
		q.exits[timing.route] = &qualityStats{}
	}
	for _, stats := range []*qualityStats{q.accounts[sess.acc.ID], q.exits[timing.route]} {
		stats.SpeedSamples++
		stats.LastTPS = tps
		stats.WindowMS = window
		if reason != "" {
			stats.HighSpeed++
		}
		switch reason {
		case "soft_tps":
			stats.SoftTPS++
		case "hard_tps":
			stats.HardTPS++
		case "buffered_burst":
			stats.BufferedBursts++
		}
	}
	q.mu.Unlock()
	if reason != "" && output >= 32 {
		h.guardPassive(ctx, timing.route, reason)
	}
	if reason != "" && q.disableFirst {
		h.penalizeQuality(ctx, sess.acc, reason, timing.started)
	}
}

func (h *Handler) penalizeQuality(ctx context.Context, acc *store.Account, reason string, started time.Time) {
	q := &h.quality
	st := h.affinityStore()
	if reason == "" || q.mode != "retry" || st == nil || !(q.cooldown || q.disable || q.disableFirst) {
		return
	}
	policy := store.GrokQualityPolicy{Started: started, DisableRepeat: q.disable, DisableFirst: q.disableFirst}
	if q.cooldown {
		policy.Cooldown = q.accountHold
		policy.IdleCooldown = q.idleHold
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	disabled, err := st.ApplyGrokQuality(writeCtx, acc, reason, policy, time.Now())
	if err != nil {
		slog.Warn("Grok quality update failed", "account_id", acc.ID, "error", err)
		return
	}
	if disabled {
		h.lb.InvalidateAccounts([]int64{acc.ID})
		q.mu.Lock()
		if stats := q.accounts[acc.ID]; stats != nil {
			stats.Disables++
		}
		q.mu.Unlock()
	}
}
