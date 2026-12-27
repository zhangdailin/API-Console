package grok

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"orchids-api/internal/audit"
	"orchids-api/internal/store"
)

func TestQualitySpeedWindows(t *testing.T) {
	p := qualitySpeedPolicy{soft: 500, hard: 1000, minMS: 1000}
	for _, tc := range []struct {
		out, reason, first, total, window int64
		strict                            bool
		want                              string
	}{
		{1589, 1470, 23385, 24375, 24375, false, ""},
		{6547, 5928, 46494, 50812, 4318, false, "hard_tps"},
		{500, 0, 2000, 3000, 1000, false, "soft_tps"},
		{1000, 0, 2000, 3000, 1000, false, "hard_tps"},
		{300, 0, 2000, 2500, 500, true, "buffered_burst"},
		{300, 0, 2000, 2500, 500, false, "soft_tps"},
		{1000, 0, 3000, 3000, 0, true, ""},
	} {
		p.strict = tc.strict
		got, _, window := p.classify(tc.out, tc.reason, tc.first, tc.total)
		if got != tc.want || window != tc.window {
			t.Errorf("%+v got %q %d", tc, got, window)
		}
	}
}

func TestQualityPersistentRoutingAndClear(t *testing.T) {
	t.Setenv("GROK_QUALITY_MODE", "retry")
	t.Setenv("GROK_QUALITY_COOLDOWN", "1")
	t.Setenv("GROK_QUALITY_DISABLE", "1")
	t.Setenv("GROK_QUALITY_AUTO_DISABLE", "0")
	h, s, _ := setupValidationHandler(t)
	a := &store.Account{AccountType: "grok", Enabled: true, OAuthAccessToken: "local"}
	ctx := t.Context()
	if err := s.CreateAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	h.penalizeQuality(ctx, a, "missing_reasoning", time.Now())
	restarted := NewHandler(nil, h.lb)
	states, err := restarted.qualityHolds(ctx, []int64{a.ID})
	if err != nil || !time.Now().Before(states[a.ID].Until) {
		t.Fatal(states, err)
	}
	req := httptest.NewRequest("POST", "/", nil)
	req.SetPathValue("id", fmt.Sprint(a.ID))
	w := httptest.NewRecorder()
	restarted.ClearQualityCooldown(w, req)
	states, err = h.qualityHolds(ctx, []int64{a.ID})
	if w.Code != 204 || err != nil || len(states) != 0 {
		t.Fatal(w.Code, err, states)
	}
}

func TestQualitySuccessfulStreamOnly(t *testing.T) {
	t.Setenv("GROK_QUALITY_MODE", "retry")
	t.Setenv("GROK_QUALITY_AUTO_DISABLE", "1")
	t.Setenv("GROK_QUALITY_HARD_TPS", "1000")
	t.Setenv("GROK_QUALITY_SOFT_TPS", "500")
	t.Setenv("GROK_QUALITY_SPEED_FAIL_CLOSED", "0")
	h, s, _ := setupValidationHandler(t)
	a := &store.Account{AccountType: "grok", Enabled: true, OAuthAccessToken: "local"}
	ctx := t.Context()
	if err := s.CreateAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sess := &chatAccountSession{acc: a, quality: qualityTiming{started: now.Add(-3 * time.Second), route: "default"}}
	result := chatOutcome{FirstToken: now.Add(-2 * time.Second), Finish: "error", Usage: map[string]any{"completion_tokens": 5000}, UsageSource: audit.UsageSourceUpstream}
	h.scoreQualitySpeed(ctx, sess, result)
	if len(h.quality.accounts) > 0 {
		t.Fatal("failed request was scored")
	}
	result.Finish = "stop"
	h.scoreQualitySpeed(ctx, sess, result)
	got, err := s.GetAccount(ctx, a.ID)
	if err != nil || got.Enabled || h.quality.accounts[a.ID].HardTPS != 1 {
		t.Fatal("speed verdict not applied", err)
	}
}
