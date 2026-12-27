package grok

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"orchids-api/internal/grok/grokbase"
	"orchids-api/internal/store"
)

type egressGuard struct {
	mode, model, pool             string
	interval, quarantine, backoff time.Duration
	minimum                       int
	thinking                      bool
}

func newEgressGuard(proxies []string) egressGuard {
	mode := os.Getenv("GROK_QUALITY_PROBE_MODE")
	switch mode {
	case "active", "hybrid", "recovery":
	default:
		return egressGuard{}
	}
	model := strings.TrimSpace(os.Getenv("GROK_QUALITY_PROBE_MODEL"))
	if model == "" {
		model = "grok-4.6"
	}
	minimum, _ := strconv.Atoi(os.Getenv("GROK_QUALITY_MIN_HEALTHY"))
	if minimum < 1 {
		minimum = 3
	}
	return egressGuard{
		mode: mode, model: model, minimum: minimum,
		pool:       fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(proxies, "\x00")))),
		interval:   max(time.Minute, qualityDuration("GROK_QUALITY_PROBE_INTERVAL", 30*time.Minute)),
		quarantine: max(time.Minute, qualityDuration("GROK_QUALITY_QUARANTINE", 5*time.Minute)),
		backoff:    max(time.Minute, qualityDuration("GROK_QUALITY_NO_ACCOUNT_BACKOFF", 5*time.Minute)),
		thinking:   os.Getenv("GROK_QUALITY_PROBE_THINKING") == "1",
	}
}
func (q *buildQuality) guardEnabled() bool {
	return q.guard.mode != "" && len(q.proxies) > 0 && (q.mode == "observe" || q.mode == "retry")
}
func proxySlot(index int) string { return "proxy-" + strconv.Itoa(index+1) }

var errProbeBusy = errors.New("probe already running or not due")
var errProbeLost = errors.New("probe lease expired")

func (q *buildQuality) canIsolate(states map[string]store.GrokEgressState) bool {
	if !q.isolate || q.mode != "retry" {
		return false
	}
	enabled := len(q.proxies)
	for _, s := range states {
		if s.Isolated {
			enabled--
		}
	}
	return enabled > q.guard.minimum
}

func (q *buildQuality) applyProbe(states map[string]store.GrokEgressState, key string, r probeResult, now time.Time) {
	s := states[key]
	s.Lease = ""
	s.LeaseUntil = time.Time{}
	s.Last = now
	s.Next = now.Add(q.guard.interval)
	s.Class, s.Reason, s.Output, s.Reasoning, s.TPS = r.Class, r.Reason, r.Output, r.Reasoning, r.TPS
	switch r.Class {
	case "healthy":
		s.Soft, s.Errors = 0, 0
		s.Isolated = false
	case "deferred":
		s.Next = now.Add(q.guard.backoff)
	case "soft":
		s.Soft++
		s.Errors = 0
	case "error":
		s.Errors++
		s.Soft = 0
	case "hard":
		s.Soft, s.Errors = 0, 0
	}
	if r.Class != "deferred" {
		if r.Class == "hard" || s.Errors >= 2 || s.Soft >= 2 || r.Class == "soft" && q.speed.strict {
			if q.canIsolate(states) {
				s.Isolated = true
			}
		}
		if s.Isolated {
			s.Next = now.Add(q.guard.quarantine)
		}
	}
	states[key] = s
}

func (h *Handler) runProbe(ctx context.Context, i int, manual bool) (probeResult, error) {
	q := &h.quality
	st := h.affinityStore()
	if !q.guardEnabled() || i < 0 || i >= len(q.proxies) || st == nil {
		return probeResult{}, errors.New("probe unavailable")
	}
	key := proxySlot(i)
	owner := grokbase.RandomRequestID()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	err := st.UpdateGrokEgress(ctx, q.guard.pool, func(states map[string]store.GrokEgressState) error {
		s := states[key]
		now := time.Now().UTC()
		if now.Before(s.LeaseUntil) || !manual && (now.Before(s.Next) || q.guard.mode == "recovery" && !s.Isolated) {
			return errProbeBusy
		}
		s.Lease = owner
		s.LeaseUntil = now.Add(2 * time.Minute)
		states[key] = s
		return nil
	})
	if err != nil {
		return probeResult{}, err
	}
	r := h.probeExit(ctx, i)
	if errors.Is(ctx.Err(), context.Canceled) {
		return probeResult{}, ctx.Err()
	}
	if ctx.Err() != nil {
		r = probeResult{Class: "error", Reason: "probe_timeout"}
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	err = st.UpdateGrokEgress(finish, q.guard.pool, func(states map[string]store.GrokEgressState) error {
		if states[key].Lease != owner {
			return errProbeLost
		}
		q.applyProbe(states, key, r, time.Now().UTC())
		return nil
	})
	return r, err
}

// Recovery is traffic-free until a quarantined route becomes due. The
// transactional recheck prevents two instances from spending quota twice.
func (h *Handler) StartQualityGuard(ctx context.Context) {
	q := &h.quality
	if !q.guardEnabled() || h.affinityStore() == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			states, err := h.affinityStore().GrokEgress(ctx, q.guard.pool)
			if err == nil {
				for i := range q.proxies {
					if ctx.Err() != nil {
						return
					}
					s := states[proxySlot(i)]
					if time.Now().Before(s.Next) || time.Now().Before(s.LeaseUntil) || q.guard.mode == "recovery" && !s.Isolated {
						continue
					}
					if _, err := h.runProbe(ctx, i, false); err != nil && !errors.Is(err, errProbeBusy) && ctx.Err() == nil {
						slog.Warn("Grok quality probe coordination failed", "slot", i+1)
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (h *Handler) HandleQualityProbe(w http.ResponseWriter, r *http.Request) {
	if !h.quality.guardEnabled() {
		http.Error(w, "quality probes are disabled", 409)
		return
	}
	slot, err := strconv.Atoi(r.PathValue("slot"))
	if err != nil || slot < 1 || slot > len(h.quality.proxies) {
		http.Error(w, "invalid proxy slot", 400)
		return
	}
	result, err := h.runProbe(r.Context(), slot-1, true)
	if errors.Is(err, errProbeBusy) {
		http.Error(w, "probe in progress", 409)
		return
	}
	if err != nil {
		http.Error(w, "probe unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(result)
}

// A passive incident invalidates any older in-flight healthy probe.
func (h *Handler) guardPassive(ctx context.Context, key, reason string) {
	q := &h.quality
	if !q.guardEnabled() || q.guard.mode == "active" || q.mode != "retry" || !q.isolate || h.affinityStore() == nil {
		return
	}
	err := h.affinityStore().UpdateGrokEgress(ctx, q.guard.pool, func(states map[string]store.GrokEgressState) error {
		s := states[key]
		if s.Isolated || !q.canIsolate(states) {
			return errProbeBusy
		}
		s.Isolated = true
		s.Reason = reason
		s.Class = "passive"
		s.Next = time.Now().UTC().Add(q.guard.quarantine)
		s.Lease = ""
		s.LeaseUntil = time.Time{}
		states[key] = s
		return nil
	})
	if err != nil && !errors.Is(err, errProbeBusy) {
		slog.Warn("Grok passive isolation failed", "slot", key)
	}
}
