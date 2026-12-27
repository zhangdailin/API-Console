package grok

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"orchids-api/internal/store"
)

func TestQualityProbeClassification(t *testing.T) {
	q := newBuildQuality()
	q.guard.thinking = true
	q.speed = qualitySpeedPolicy{soft: 500, hard: 1000, minMS: 1000}
	for _, tc := range []struct {
		marker         string
		output, reason int
		want           string
	}{
		{"QUALITY_OK", 64, 15, "healthy"}, {"QUALITY_OK", 64, 0, "hard"}, {"QUALITY_OK", 31, 12, "soft"}, {"wrong", 80, 20, "hard"},
	} {
		data := fmt.Sprintf("data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"text\":%q}]}],\"usage\":{\"output_tokens\":%d,\"output_tokens_details\":{\"reasoning_tokens\":%d}}}}\n\n", tc.marker, tc.output, tc.reason)
		got := q.readProbe(strings.NewReader(data), time.Now().Add(-2*time.Second))
		if got.Class != tc.want {
			t.Fatal(tc, got)
		}
	}
	if got := q.readProbe(strings.NewReader("data: [DONE]\n\n"), time.Now()); got.Class != "error" {
		t.Fatal(got)
	}
}

func enableTestGuard(t *testing.T, proxies string) {
	t.Helper()
	for k, v := range map[string]string{"MODE": "retry", "PROXIES": proxies, "ISOLATE": "1", "PROBE_MODE": "hybrid", "MIN_HEALTHY": "1", "PROBE_MODEL": "grok-4.5", "PROBE_THINKING": "0", "SPEED_FAIL_CLOSED": "0", "SOFT_TPS": "500000", "HARD_TPS": "1000000"} {
		t.Setenv("GROK_QUALITY_"+k, v)
	}
}

func TestQualityProbeRealProxyAndRecovery(t *testing.T) {
	var calls atomic.Int32
	var valid atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if !r.URL.IsAbs() || r.URL.Path != "/v1/responses" || !strings.Contains(string(raw), "QUALITY_OK") {
			t.Error("unexpected proxy request")
		}
		marker := "wrong"
		if valid.Load() {
			marker = "QUALITY_OK"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n")
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"text\":%q}]}],\"usage\":{\"output_tokens\":40}}}\n\n", marker)
	}))
	defer proxy.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected direct request") }))
	defer origin.Close()
	enableTestGuard(t, proxy.URL+" "+origin.URL)
	h, st, closeHandler := setupCompactionHandler(t, origin)
	defer closeHandler()
	ctx := t.Context()
	result, err := h.runProbe(ctx, 0, true)
	if err != nil || result.Class != "hard" || calls.Load() != 1 {
		t.Fatal(result, err, calls.Load())
	}
	peer := NewHandler(h.configSnapshot(), h.lb)
	states, err := peer.guardStates(ctx)
	if err != nil || !states["proxy-1"].Isolated {
		t.Fatal(states, err)
	}
	slot, _, err := peer.quality.route(peer.configSnapshot(), time.Now().Add(time.Hour), states)
	if err != nil || slot != "proxy-2" {
		t.Fatal(slot, err)
	}
	if _, err := h.runProbe(ctx, 0, false); !errors.Is(err, errProbeBusy) {
		t.Fatal(err)
	}
	before := states["proxy-1"].Next
	if _, err := h.runProbe(ctx, 0, true); err != nil {
		t.Fatal(err)
	}
	states, _ = h.guardStates(ctx)
	if !states["proxy-1"].Isolated || !states["proxy-1"].Next.After(before) {
		t.Fatal("failed recovery did not extend quarantine")
	}
	valid.Store(true)
	result, err = h.runProbe(ctx, 0, true)
	states, _ = h.guardStates(ctx)
	if err != nil || result.Class != "healthy" || states["proxy-1"].Isolated {
		t.Fatal(result, states, err)
	}
	if err := st.WalkGrokQuality(ctx, time.Now().Add(-time.Hour), time.Now(), func(store.GrokQualityEvent) { t.Error("probe leaked to request history") }); err != nil {
		t.Fatal(err)
	}
}

func TestQualityGuardRaceAndBackoff(t *testing.T) {
	enableTestGuard(t, "http://127.0.0.1:8111 http://127.0.0.1:8112")
	h, _, _ := setupValidationHandler(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	for _, slot := range []string{"proxy-1", "proxy-2"} {
		wg.Go(func() { h.guardPassive(ctx, slot, "hard_tps") })
	}
	wg.Wait()
	states, err := h.guardStates(ctx)
	if err != nil || states["proxy-1"].Isolated == states["proxy-2"].Isolated {
		t.Fatal(states, err)
	}
	i := 0
	if states["proxy-1"].Isolated {
		i = 1
	}
	r, err := h.runProbe(ctx, i, true)
	if err != nil || r.Class != "deferred" {
		t.Fatal(r, err)
	}
	states, _ = h.guardStates(ctx)
	s := states[proxySlot(i)]
	if s.Isolated || s.Errors != 0 || !s.Next.After(time.Now()) {
		t.Fatal(s)
	}
}

func TestQualityProbeLeaseAndDisable(t *testing.T) {
	enableTestGuard(t, "http://127.0.0.1:8111")
	h, st, _ := setupValidationHandler(t)
	ctx := context.Background()
	err := st.UpdateGrokEgress(ctx, h.quality.guard.pool, func(states map[string]store.GrokEgressState) error {
		states["proxy-1"] = store.GrokEgressState{Lease: "secret-owner", LeaseUntil: time.Now().Add(time.Minute)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.runProbe(ctx, 0, true); !errors.Is(err, errProbeBusy) {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.HandleQuality(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret-owner") || strings.Contains(w.Body.String(), "8111") {
		t.Fatal("leaking slot metadata")
	}
	t.Setenv("GROK_QUALITY_PROBE_MODE", "")
	q := newBuildQuality()
	if q.guardEnabled() {
		t.Fatal("unexpected automatic model call")
	}
}
