package store

import (
	"testing"
	"time"
)

func TestGrokQualityStreamRetentionAndCursor(t *testing.T) {
	s, mini := newTestRedisStore(t, "history:")
	now := time.Now().UTC()
	ctx := t.Context()
	mini.SetTime(now.Add(-8 * 24 * time.Hour))
	if err := s.AppendGrokQuality(ctx, GrokQualityEvent{CreatedAt: now.Add(-8 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	mini.SetTime(now)
	for i := 1; i <= 515; i++ {
		if err := s.AppendGrokQuality(ctx, GrokQualityEvent{CreatedAt: now, Attempt: i}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.client.XLen(ctx, s.qualityHistoryKey()).Result(); err != nil || n != 515 {
		t.Fatal(n, err)
	}
	want := 515
	err := s.WalkGrokQuality(ctx, now, now.Add(time.Second), func(e GrokQualityEvent) {
		if e.Attempt != want {
			t.Fatalf("wanted %d got %d", want, e.Attempt)
		}
		want--
	})
	if err != nil || want != 0 {
		t.Fatal(err, want)
	}
	mini.FastForward(GrokHistoryRetention + time.Second)
	if mini.Exists(s.qualityHistoryKey()) {
		t.Fatal("inactive history never expired")
	}
}
