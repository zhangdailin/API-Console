package grok

import (
	"context"
	"errors"
	"io"
	"net/http"
	"orchids-api/internal/config"
	"orchids-api/internal/store"
	"strings"
	"testing"
	"time"
)

func qualityFixture(text string) string {
	return "data: {\"type\":\"response.output_text.delta\",\"delta\":\"" + text + "\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
}
func TestQualityDelivery(t *testing.T) {
	for _, tc := range []struct {
		mode       string
		safe, fail bool
		calls      int
	}{
		{"off", true, false, 1}, {"observe", true, false, 1}, {"retry", false, false, 1}, {"retry", true, true, 2}, {"retry", true, false, 2},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("GROK_QUALITY_MODE", tc.mode)
			t.Setenv("GROK_QUALITY_ON_EXHAUSTED", "fail_open")
			t.Setenv("GROK_QUALITY_MAX_ATTEMPTS", "6")
			t.Setenv("GROK_QUALITY_PROXIES", "")
			h := &Handler{quality: newBuildQuality(), cfg: &config.Config{}}
			sess := &chatAccountSession{acc: &store.Account{ID: 1}}
			first := qualityFixture(strings.Repeat("x", 160))
			second := qualityFixture("ok")
			calls := 0
			call := func() (*http.Response, error) {
				calls++
				text := first
				if sess.acc.ID == 2 {
					if tc.fail {
						return nil, errors.New("failed")
					}
					text = second
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(text))}, nil
			}
			next := func(ids []int64) (*chatAccountSession, error) {
				if len(ids) != 1 || ids[0] != 1 {
					t.Fatal(ids)
				}
				return &chatAccountSession{acc: &store.Account{ID: 2}}, nil
			}
			var client *http.Client
			resp, err := h.qualityRequest(context.Background(), sess, map[string]any{"reasoning": map[string]any{"effort": "low"}}, call, next, func() bool { return true }, tc.safe, &client)()
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			want, id := first, int64(1)
			if tc.calls == 2 && !tc.fail {
				want, id = second, 2
			}
			if err != nil || string(raw) != want || sess.acc.ID != id || calls != tc.calls {
				t.Fatalf("account=%d calls=%d err=%v body=%s", sess.acc.ID, calls, err, raw)
			}
			if tc.mode == "off" {
				if len(h.quality.accounts) != 0 {
					t.Fatal("off recorded")
				}
			} else if h.quality.accounts[1].MissingReasoning != 1 {
				t.Fatal("missing verdict")
			}
		})
	}
}

func TestQualitySignals(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name             string
		scan             qualityScan
		expired, release bool
		reason           string
	}{
		{"short", qualityScan{visible: 28, done: true}, false, true, ""},
		{"missing", qualityScan{visible: 29}, false, true, "missing_reasoning"},
		{"stub waits", qualityScan{visible: 29, stub: true}, false, false, ""},
		{"stub expires", qualityScan{visible: 29, stub: true}, true, true, "missing_reasoning"},
		{"pure tool", qualityScan{tool: true, done: true}, false, true, ""},
		{"usage fallback", qualityScan{tool: true, done: true, output: 12}, false, true, "missing_reasoning"},
		{"empty", qualityScan{done: true}, false, true, "empty_stream"},
		{"cipher floor", qualityScan{cipher: 400, reasoning: 100, visible: 150, done: true}, false, true, ""},
		{"cipher short", qualityScan{cipher: 399, reasoning: 100, visible: 150, done: true}, false, true, "suspect_encrypted"},
		{"burst", qualityScan{first: now.Add(-1999 * time.Millisecond), reasoning: 80, visible: 32}, false, true, "reasoning_burst"},
		{"ratio", qualityScan{plain: true, first: now, reasoning: 80, output: 100}, false, true, "reasoning_burst"},
		{"slow", qualityScan{plain: true, first: now.Add(-2 * time.Second), reasoning: 80, output: 100}, false, true, ""},
	} {
		release, reason := tc.scan.decide(now, tc.expired)
		if release != tc.release || reason != tc.reason {
			t.Errorf("%s: %v %q", tc.name, release, reason)
		}
	}
}

func TestQualityRetryBudget(t *testing.T) {
	for _, tc := range []struct {
		mode        string
		safe        bool
		limit, want int
		reject      bool
	}{
		{"fail_closed", true, 3, 3, false}, {"fail_closed", true, 2, 2, true}, {"fail_open", true, 2, 2, false}, {"fail_closed", false, 3, 1, true},
	} {
		t.Setenv("GROK_QUALITY_MODE", "retry")
		t.Setenv("GROK_QUALITY_PROXIES", "")
		t.Setenv("GROK_QUALITY_ON_EXHAUSTED", tc.mode)
		h := &Handler{quality: newBuildQuality(), cfg: &config.Config{}}
		h.quality.maxAttempts = tc.limit
		sess := &chatAccountSession{acc: &store.Account{ID: 1}}
		calls := 0
		call := func() (*http.Response, error) {
			calls++
			text := strings.Repeat("x", 100)
			if calls == 3 {
				text = "ok"
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(qualityFixture(text)))}, nil
		}
		next := func(ids []int64) (*chatAccountSession, error) {
			if len(ids) != calls {
				t.Fatal(ids)
			}
			return &chatAccountSession{acc: &store.Account{ID: int64(calls + 1)}}, nil
		}
		var client *http.Client
		resp, err := h.qualityRequest(t.Context(), sess, map[string]any{"reasoning": map[string]any{"effort": "low"}}, call, next, func() bool { return true }, tc.safe, &client)()
		if calls != tc.want || sess.acc.ID != int64(tc.want) || errors.Is(err, errQualityExhausted) != tc.reject {
			t.Fatal(tc, calls, err)
		}
		if tc.reject {
			answer, ok := grokRequestFailure(err)
			if !ok || answer.Status != 503 || answer.Code != "quality_degraded" || shouldSwitchGrokAccount(err) || markAllGrokAccountStatuses(err) {
				t.Fatal(answer)
			}
		} else {
			if resp == nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		}
	}
}

func TestQualityDynamicReplaySafety(t *testing.T) {
	for _, kind := range []string{"function", "web_search", "mcp", "future_hosted"} {
		payload := map[string]any{"input": []any{map[string]any{"type": "additional_tools", "tools": []any{map[string]any{"type": "namespace", "tools": []any{map[string]any{"type": kind}}}}}}}
		if qualityUnsafePayload(payload) != (kind != "function") {
			t.Fatal(kind)
		}
	}
}

func TestQualityIsolationRecovery(t *testing.T) {
	t.Setenv("GROK_QUALITY_PROXIES", "http://localhost:8101 http://localhost:8102")
	q := newBuildQuality()
	q.mode = "observe"
	q.disable = true
	q.cooldown = true
	q.isolate = true
	now := time.Now()
	for range 2 {
		q.record(1, "proxy-1", "missing_reasoning", now)
		if !q.accounts[1].Until.IsZero() || !q.exits["proxy-1"].Until.IsZero() {
			t.Fatal("observe penalized")
		}
	}
	q.mode = "retry"
	q.record(2, "proxy-1", "missing_reasoning", now)
	q.record(2, "proxy-1", "missing_reasoning", now)
	for _, d := range []time.Duration{0, 6 * time.Minute} {
		key, _, err := q.route(&config.Config{}, now.Add(d), nil)
		if err != nil || (key == "proxy-1") != (d > 0) {
			t.Fatal(key, err)
		}
	}
}

func TestQualityHoldTimeoutKeepsStream(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	raw := qualityFixture(strings.Repeat("x", 40))
	go func() {
		defer w.Close()
		_, _ = io.WriteString(w, ": ping\n\n")
		time.Sleep(35 * time.Millisecond)
		_, _ = io.WriteString(w, raw)
	}()
	b := &qualityBody{ctx: t.Context(), ReadCloser: r, scan: &qualityScan{report: func(string) {}}, stream: true}
	out, bad := holdQuality(b, 10*time.Millisecond)
	defer out.Close()
	data, err := io.ReadAll(out)
	if !bad || err != nil || string(data) != ": ping\n\n"+raw {
		t.Fatalf("bad=%v err=%v data=%q", bad, err, data)
	}
}

func TestQualityCanceledRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, w := io.Pipe()
	defer w.Close()
	go func() { _, _ = io.WriteString(w, ": ping\n\n"); cancel() }()
	b := &qualityBody{ctx: ctx, ReadCloser: r, scan: &qualityScan{report: func(string) { t.Error("canceled request was scored") }}, stream: true}
	out, bad := holdQuality(b, time.Millisecond)
	defer out.Close()
	if _, err := io.ReadAll(out); bad || !errors.Is(err, context.Canceled) {
		t.Fatal(bad, err)
	}
}

func TestQualityTerminalEvidence(t *testing.T) {
	for _, event := range []string{
		`{"type":"response.failed","response":{"status":"failed"}}`,
		`{"type":"response.incomplete","response":{"status":"incomplete"}}`,
		`{"type":"response.completed"}`,
		`{"type":"response.completed","response":{"output":[{"type":"reasoning","summary":[{"text":"summary"}]}]}}`,
		`{"type":"error"}`,
	} {
		raw := "data: " + event + "\n\n"
		scan := &qualityScan{report: func(string) {}}
		out, bad := holdQuality(&qualityBody{ReadCloser: io.NopCloser(strings.NewReader(raw)), scan: scan, stream: true}, time.Second)
		out.Close()
		if !bad || scan.verdict != "empty_stream" {
			t.Errorf("%s: %s", event, scan.verdict)
		}
	}
}

func TestQualityEmptyDoesNotDisable(t *testing.T) {
	q := newBuildQuality()
	q.mode = "retry"
	q.cooldown = true
	q.disable = true
	now := time.Now()
	for range 3 {
		q.record(1, "default", "empty_stream", now)
	}
	if a := q.accounts[1]; a.Consecutive != 0 || a.EmptyStreams != 3 {
		t.Fatal(a)
	}
	if shouldSwitchGrokAccount(errQualityEmpty) || markAllGrokAccountStatuses(errQualityEmpty) {
		t.Fatal("quality error escaped retry budget")
	}
}

func TestQualityReplacementLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name                                           string
		successAt, limit, status, wantOwner, wantCalls int
		closed                                         bool
	}{
		{"recover", 3, 6, 500, 3, 3, false},
		{"fallback", 0, 6, 500, 1, 6, false},
		{"exhaust", 0, 6, 500, 1, 6, true},
		{"invalid request", 0, 6, 400, 1, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GROK_QUALITY_MODE", "retry")
			t.Setenv("GROK_QUALITY_PROXIES", "")
			log := &parityAuditLog{}
			h := &Handler{quality: newBuildQuality(), cfg: &config.Config{}, auditLogger: log}
			h.quality.maxAttempts = tc.limit
			h.quality.failClosed = tc.closed
			released := map[int]int{}
			reserve := func(id int) *chatAccountSession {
				return &chatAccountSession{acc: &store.Account{ID: int64(id)}, release: func() { released[id]++ }}
			}
			sess := reserve(1)
			calls := 0
			first := qualityFixture(strings.Repeat("a", 80))
			call := func() (*http.Response, error) {
				calls++
				if sess.acc.ID != int64(calls) {
					t.Fatal("reused account", sess.acc.ID)
				}
				raw := first
				if calls == tc.successAt {
					raw = qualityFixture("ok")
				} else if calls > 1 {
					return nil, newCLIUpstreamError(tc.status, http.Header{}, nil)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(raw))}, nil
			}
			next := func(used []int64) (*chatAccountSession, error) { return reserve(len(used) + 1), nil }
			var client *http.Client
			resp, err := h.qualityRequest(t.Context(), sess, map[string]any{"reasoning": map[string]any{"effort": "low"}}, call, next, func() bool { return true }, true, &client)()
			if errors.Is(err, errQualityExhausted) != tc.closed || calls != tc.wantCalls || int(sess.acc.ID) != tc.wantOwner {
				t.Fatal(calls, sess.acc.ID, err)
			}
			if resp != nil {
				raw, readErr := io.ReadAll(resp.Body)
				resp.Body.Close()
				want := first
				if tc.successAt != 0 {
					want = qualityFixture("ok")
				}
				if readErr != nil || string(raw) != want {
					t.Fatal(string(raw), readErr)
				}
			} else if !tc.closed {
				t.Fatal(err)
			}
			if len(log.events) != calls {
				t.Fatal(len(log.events), calls)
			}
			if released[tc.wantOwner] != 0 {
				t.Fatal("released owner before delivery")
			}
			sess.Close()
			for i, event := range log.events {
				if event.AccountID != int64(i+1) || event.Attempt != i+1 || released[i+1] != 1 {
					t.Fatal(i, event.AccountID, event.Attempt, released)
				}
			}
		})
	}
}

func TestQualitySearchHistory(t *testing.T) {
	search := map[string]any{"type": "tool_search_output", "tools": []any{map[string]any{"type": "mcp"}}}
	p := map[string]any{"input": []any{search}}
	if qualityUnsafePayload(p) {
		t.Fatal("inactive server history blocked replay")
	}
	search["execution"] = "client"
	if !qualityUnsafePayload(p) {
		t.Fatal("active hosted declaration allowed replay")
	}
}

func TestQualityHeldIdle(t *testing.T) {
	scan := &qualityScan{report: func(string) {}}
	b := &qualityBody{ReadCloser: io.NopCloser(qualityReadError{ErrGrokSemanticIdle}), scan: scan, stream: true}
	out, bad := holdQuality(b, time.Second)
	defer out.Close()
	if !bad || scan.verdict != "empty_stream" {
		t.Fatal(bad, scan.verdict)
	}
}
