package store

import (
	"sync"
	"testing"
	"time"
)

func TestQualityAtomicHoldAndRepeat(t *testing.T) {
	s, mini := newTestRedisStore(t, "quality:")
	other, err := New(Options{RedisAddr: mini.Addr(), RedisPrefix: "quality:"})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx := t.Context()
	a := &Account{Enabled: true, AccountType: "grok", OAuthAccessToken: "before"}
	if err := s.CreateAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	policy := GrokQualityPolicy{Cooldown: 12 * time.Hour, IdleCooldown: 15 * time.Minute, DisableRepeat: true, Started: now.Add(-time.Minute)}
	var wg sync.WaitGroup
	for _, st := range []*Store{s, other, s, other} {
		wg.Go(func() {
			if disabled, err := st.ApplyGrokQuality(ctx, a, "missing_reasoning", policy, now); err != nil || disabled {
				t.Errorf("overlapping verdict: %v %v", disabled, err)
			}
		})
	}
	wg.Wait()
	states, err := other.GrokQualityStates(ctx, nil)
	if err != nil || !states[a.ID].ThinkingStrike || !states[a.ID].Until.Equal(now.Add(12*time.Hour)) {
		t.Fatal(states, err)
	}
	policy.Started = now.Add(13 * time.Hour)
	if disabled, err := other.ApplyGrokQuality(ctx, a, "missing_reasoning", policy, policy.Started); err != nil || !disabled {
		t.Fatal(disabled, err)
	}
	got, err := s.GetAccount(ctx, a.ID)
	if err != nil || got.Enabled || got.OAuthAccessToken != "before" {
		t.Fatal(err)
	}
}

func TestQualityClearIdleAndCredentialChange(t *testing.T) {
	s, _ := newTestRedisStore(t, "quality:")
	ctx := t.Context()
	a := &Account{Enabled: true, AccountType: "grok", OAuthAccessToken: "before"}
	if err := s.CreateAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	stale := *a
	now := time.Now()
	policy := GrokQualityPolicy{IdleCooldown: 15 * time.Minute, DisableFirst: true}
	if disabled, err := s.ApplyGrokQuality(ctx, a, "empty_stream", policy, now); err != nil || disabled {
		t.Fatal(disabled, err)
	}
	states, err := s.GrokQualityStates(ctx, []int64{a.ID})
	if err != nil || states[a.ID].ThinkingStrike || !states[a.ID].Until.Equal(now.Add(15*time.Minute)) {
		t.Fatal(states, err)
	}
	if err := s.ClearGrokQuality(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if states, err := s.GrokQualityStates(ctx, nil); err != nil || len(states) != 0 {
		t.Fatal(states, err)
	}
	a.OAuthAccessToken = "rotated"
	if err := s.UpdateAccount(ctx, a); err != nil {
		t.Fatal(err)
	}
	if disabled, err := s.ApplyGrokQuality(ctx, &stale, "hard_tps", policy, now); err != nil || disabled {
		t.Fatal(disabled, err)
	}
	if disabled, err := s.ApplyGrokQuality(ctx, a, "soft_tps", policy, now); err != nil || !disabled {
		t.Fatal(disabled, err)
	}
}
