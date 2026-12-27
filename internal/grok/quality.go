package grok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"orchids-api/internal/config"
	"orchids-api/internal/grok/grokbase"
	"orchids-api/internal/httpclient"
	"orchids-api/internal/responses"
	"orchids-api/internal/store"
)

type qualityClientKey struct{}

func withQualityClient(ctx context.Context, c *http.Client) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, qualityClientKey{}, c)
}

type qualityStats struct {
	SpeedSamples, SoftTPS, HardTPS, BufferedBursts                                         int
	LastTPS                                                                                float64
	WindowMS                                                                               int64
	Bursts, EmptyStreams                                                                   int
	Samples, MissingReasoning, SuspectEncrypted, HighSpeed, Consecutive, Retries, Disables int
	Until                                                                                  time.Time
	Last                                                                                   time.Time
}

func (s *qualityStats) add(reason string, now time.Time) {
	s.Samples++
	s.Last = now
	switch reason {
	case "reasoning_burst":
		s.Bursts++
	case "empty_stream":
		s.EmptyStreams++
		return
	case "missing_reasoning":
		s.MissingReasoning++
	case "suspect_encrypted":
		s.SuspectEncrypted++

	default:
		s.Consecutive = 0
		return
	}
	s.Consecutive++
}

var errQualityEmpty = errors.New("Grok returned an empty stream")
var errQualityExhausted = errors.New("no acceptable Grok response within the quality budget")

type buildQuality struct {
	guard                      egressGuard
	speed                      qualitySpeedPolicy
	disableFirst               bool
	accountHold, idleHold      time.Duration
	maxAttempts                int
	failClosed                 bool
	mode                       string
	cooldown, disable, isolate bool
	proxies                    []string
	mu                         sync.Mutex
	next                       int
	accounts                   map[int64]*qualityStats
	exits                      map[string]*qualityStats
}

func newBuildQuality() buildQuality {
	mode := os.Getenv("GROK_QUALITY_MODE")
	if mode != "observe" && mode != "retry" {
		mode = "off"
	}
	// Proxy URLs may contain credentials. Keep them out of config APIs and logs.
	attempts, _ := strconv.Atoi(os.Getenv("GROK_QUALITY_MAX_ATTEMPTS"))
	if attempts < 1 {
		attempts = 6
	}
	proxies := strings.Fields(os.Getenv("GROK_QUALITY_PROXIES"))
	return buildQuality{
		guard:        newEgressGuard(proxies),
		speed:        qualitySpeedConfig(),
		disableFirst: os.Getenv("GROK_QUALITY_AUTO_DISABLE") == "1",
		accountHold:  qualityDuration("GROK_QUALITY_ACCOUNT_COOLDOWN", 12*time.Hour),
		idleHold:     qualityDuration("GROK_QUALITY_IDLE_COOLDOWN", 15*time.Minute),
		maxAttempts:  min(attempts, config.GenerationMaxAttempts),
		failClosed:   os.Getenv("GROK_QUALITY_ON_EXHAUSTED") != "fail_open",
		mode:         mode,
		cooldown:     os.Getenv("GROK_QUALITY_COOLDOWN") == "1",
		disable:      os.Getenv("GROK_QUALITY_DISABLE") == "1",
		isolate:      os.Getenv("GROK_QUALITY_ISOLATE") == "1",
		proxies:      proxies,
		accounts:     make(map[int64]*qualityStats),
		exits:        make(map[string]*qualityStats),
	}
}

func (q *buildQuality) proxyClient(cfg *config.Config, i int) (*http.Client, error) {
	u, err := config.ParseProxyURL(q.proxies[i])
	if err != nil || u == nil {
		return nil, errors.New("invalid Grok quality proxy")
	}
	if cfg == nil {
		cfg = &config.Config{}
	}
	c := cfg.Clone()
	c.ProxyURL = u.String()
	c.ProxyUser = ""
	c.ProxyPass = ""
	c.ProxyHTTP = ""
	c.ProxyHTTPS = ""
	c.ProxyBypass = nil
	return httpclient.GetSharedBrowserHTTPClientWithLimits("cli|"+httpclient.GenerateProxyKeyFromConfig(c), c.UpstreamRequestTimeout(), 0, httpclient.ProxyFuncFromConfig(c), c), nil
}

func (h *Handler) guardStates(ctx context.Context) (map[string]store.GrokEgressState, error) {
	q := &h.quality
	if !q.guardEnabled() {
		return nil, nil
	}
	if h.affinityStore() == nil {
		return nil, errors.New("quality storage unavailable")
	}
	return h.affinityStore().GrokEgress(ctx, q.guard.pool)
}

func (q *buildQuality) route(cfg *config.Config, now time.Time, states map[string]store.GrokEgressState) (string, *http.Client, error) {
	if len(q.proxies) == 0 {
		return "default", nil, nil
	}
	q.mu.Lock()
	for range q.proxies {
		i := q.next % len(q.proxies)
		q.next = (i + 1) % len(q.proxies)
		key := proxySlot(i)
		if states[key].Isolated {
			continue
		}
		if e := q.exits[key]; e != nil && now.Before(e.Until) {
			continue
		}
		q.mu.Unlock()
		client, err := q.proxyClient(cfg, i)
		return key, client, err
	}
	q.mu.Unlock()
	return "", nil, errors.New("all Grok quality proxies isolated")
}

func (q *buildQuality) record(id int64, key, reason string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.accounts[id] == nil {
		q.accounts[id] = &qualityStats{}
	}
	if q.exits[key] == nil {
		q.exits[key] = &qualityStats{}
	}
	a, e := q.accounts[id], q.exits[key]
	a.add(reason, now)
	e.add(reason, now)
	if reason == "" && !now.Before(e.Until) {
		e.Until = time.Time{}
	}
	if q.mode != "retry" || reason == "" || reason == "empty_stream" {
		return
	}
	if !q.guardEnabled() && q.isolate && len(q.proxies) > 1 && e.Consecutive >= 2 && !now.Before(e.Until) {
		// Never quarantine the last available configured path.
		for i := range q.proxies {
			other := fmt.Sprintf("proxy-%d", i+1)
			if other != key && (q.exits[other] == nil || !now.Before(q.exits[other].Until)) {
				e.Until = now.Add(5 * time.Minute)
				break
			}
		}
	}
}

func (h *Handler) ClearQualityCooldown(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "invalid account ID", 400)
		return
	}
	st := h.affinityStore()
	if st == nil || st.ClearGrokQuality(r.Context(), id) != nil {
		http.Error(w, "quality storage unavailable", 503)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) HandleQuality(w http.ResponseWriter, r *http.Request) {
	q := &h.quality
	nodes, readErr := h.guardStates(r.Context())
	if readErr != nil {
		http.Error(w, "quality storage unavailable", 503)
		return
	}
	for key, s := range nodes {
		s.Lease = ""
		nodes[key] = s
	}
	var states map[int64]store.GrokQualityState
	if st := h.affinityStore(); st != nil {
		var err error
		states, err = st.GrokQualityStates(r.Context(), nil)
		if err != nil {
			http.Error(w, "quality storage unavailable", 503)
			return
		}
	}
	q.mu.Lock()
	accounts := make(map[int64]qualityStats, len(q.accounts))
	for id, stats := range q.accounts {
		accounts[id] = *stats
	}
	for id, state := range states {
		a := accounts[id]
		a.Until = state.Until
		accounts[id] = a
	}
	data, err := json.Marshal(map[string]any{"mode": q.mode, "accounts": accounts, "exits": q.exits, "health": states, "guard": nodes, "probeMode": q.guard.mode})
	q.mu.Unlock()
	if err != nil {
		http.Error(w, "quality snapshot failed", 500)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

type qualityCall = func() (*http.Response, error)

func (h *Handler) qualityRequest(ctx context.Context, sess *chatAccountSession, payload map[string]any, call qualityCall, next func([]int64) (*chatAccountSession, error), canCall func() bool, safe bool, client **http.Client) qualityCall {
	q := &h.quality
	if q.mode != "observe" && q.mode != "retry" {
		return call
	}
	if responses.ClassifyCompactionPayload(payload) != responses.CompactionNone {
		return call
	}
	safe = safe && !qualityUnsafePayload(payload)
	var used []int64
	var empty bool
	once := func(hold bool) (response *http.Response, failure error, rejected bool) {
		started := time.Now()
		acc := sess.acc
		defer func() {
			if !hold || ctx.Err() != nil {
				return
			}
			stage := "quality_retry"
			auditErr := failure
			if rejected {
				stage = "quality_hold"
				if empty {
					auditErr = errQualityEmpty
				} else {
					auditErr = errQualityExhausted
				}
			} else if len(used) <= 1 {
				return
			}
			h.auditAttemptDiagnostic(ctx, grokbase.Attempt{Account: acc, Provider: ProviderBuild, Number: len(used), Started: started, Err: auditErr, Stage: stage, Response: response})
		}()
		id := sess.acc.ID
		empty = false
		used = append(used, id)

		states, readErr := h.guardStates(ctx)
		if readErr != nil {
			return nil, errors.New("Grok quality storage unavailable"), false
		}
		key, c, err := q.route(h.configSnapshot(), time.Now(), states)
		if err != nil {
			return nil, err, false
		}
		*client = c
		resp, err := call()
		if err != nil || resp == nil || resp.StatusCode != 200 {
			return resp, err, false
		}
		stream := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
		model, _ := payload["model"].(string)
		event := store.GrokQualityEvent{Attempt: len(used), AccountID: id, AccountName: acc.Name, Node: key, Model: model}
		if stream {
			sess.quality = qualityTiming{started: started, route: key, event: event}
		}
		reasoning, _ := payload["reasoning"].(map[string]any)
		effort, _ := reasoning["effort"].(string)
		if effort == "" || effort == "none" || effort == "disabled" || effort == "off" {
			return resp, nil, false
		}
		var scan *qualityScan
		scan = &qualityScan{report: func(reason string) {
			if ctx.Err() != nil {
				return
			}
			q.record(id, key, reason, time.Now())
			if stream && reason != "" && reason != "empty_stream" {
				event.Reason = reason
				event.Output = int64(scan.output)
				event.Reasoning = int64(scan.reasoning)
				event.TotalMS = time.Since(started).Milliseconds()
				if !scan.first.IsZero() {
					event.FirstMS = scan.first.Sub(started).Milliseconds()
				}
				h.saveQualityEvent(ctx, event)
			}
			h.penalizeQuality(ctx, acc, reason, started)
		}}
		if stream {
			sess.quality.scan = scan
		}
		body := &qualityBody{ctx: ctx, ReadCloser: resp.Body, scan: scan, stream: stream}
		resp.Body = body
		if hold && body.stream {
			var bad bool
			resp.Body, bad = holdQuality(body, 30*time.Second)
			if bad {
				empty = scan.verdict == "empty_stream" || scan.failed
			}
			return resp, nil, bad
		}
		return resp, nil, false
	}
	return func() (*http.Response, error) {
		hold := q.mode == "retry"
		resp, err, bad := once(hold)
		if err == nil && resp != nil && ctx.Err() != nil {
			resp.Body.Close()
			return nil, context.Cause(ctx)
		}
		if err != nil || !bad {
			return resp, err
		}
		limit := min(q.maxAttempts, grokbase.AccountSwitchBudget(h.configSnapshot()))
		for safe && len(used) < limit && ctx.Err() == nil && canCall() {
			alt, openErr := next(used)
			if openErr != nil || alt == nil {
				break
			}
			wasEmpty := empty
			original := *sess
			*sess = *alt
			q.mu.Lock()
			if stats := q.accounts[original.acc.ID]; stats != nil {
				stats.Retries++
			}
			q.mu.Unlock()
			replacement, failure, rejected := once(true)
			// Keep the previous lease and body available until an alternative
			// can replace them. A transient error spends this candidate, not
			// the remaining account budget.
			if failure != nil || replacement == nil || (empty && !wasEmpty && !q.failClosed) {
				if replacement != nil {
					replacement.Body.Close()
				}
				empty = wasEmpty
				sess.Close()
				*sess = original
				if failure != nil && !shouldSwitchGrokAccount(failure) {
					break
				}
				continue
			}
			original.Close()
			resp.Body.Close()
			resp = replacement
			if ctx.Err() != nil {
				resp.Body.Close()
				return nil, context.Cause(ctx)
			}
			if !rejected {
				return resp, nil
			}
		}
		if ctx.Err() != nil {
			resp.Body.Close()
			return nil, context.Cause(ctx)
		}
		if empty {
			resp.Body.Close()
			return nil, errQualityEmpty
		}
		if q.failClosed {
			resp.Body.Close()
			return nil, errQualityExhausted
		}
		return resp, nil
	}
}
