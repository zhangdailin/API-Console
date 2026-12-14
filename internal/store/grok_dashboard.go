package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// GrokDashboardQuota is an admin-only observation. It must never participate in
// account selection, credential refresh, usage decrements, or cooldown recovery.
type GrokDashboardQuota struct {
	Plan        string    `json:"plan"`
	BudgetCents int32     `json:"budget_cents"`
	UsedCents   int32     `json:"used_cents"`
	ResetAt     time.Time `json:"reset_at"`
	SyncedAt    time.Time `json:"synced_at"`
}

func (q GrokDashboardQuota) Current(now time.Time) bool {
	return q.Plan != "" && len(q.Plan) <= 96 && q.BudgetCents >= 0 && q.UsedCents >= 0 &&
		!q.SyncedAt.IsZero() && q.ResetAt.After(now) && q.ResetAt.After(q.SyncedAt)
}

// GrokDashboardSources links a Build login to Web only for an unambiguous
// one-to-one user ID. Email, display name and team membership are not identity.
func GrokDashboardSources(accounts []*Account) map[int64]*Account {
	out := make(map[int64]*Account)
	web := make(map[string]*Account)
	build := make(map[string]*Account)
	for _, a := range accounts {
		if a == nil {
			continue
		}
		id := strings.TrimSpace(a.UserID)
		var byUser map[string]*Account
		switch a.GrokPlane() {
		case GrokProviderWeb:
			out[a.ID] = a
			byUser = web
		case GrokProviderBuild:
			byUser = build
		default:
			continue
		}
		if id == "" {
			continue
		}
		if _, seen := byUser[id]; seen {
			byUser[id] = nil
		} else {
			byUser[id] = a
		}
	}
	for id, b := range build {
		if b != nil && web[id] != nil {
			out[b.ID] = web[id]
		}
	}
	return out
}

// A late response for a replaced cookie is unreachable from the new login.
func (s *Store) GrokDashboardKey(a *Account) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{a.UserID, a.ClientCookie, a.RefreshToken, a.Token}, "\x00")))
	return fmt.Sprintf("%sgrok:dashboard:%d:%x", s.prefix, a.ID, digest)
}

// A failed sync invalidates only the management snapshot, never provider state.
func (s *Store) SaveGrokDashboard(ctx context.Context, source *Account, q *GrokDashboardQuota) error {
	key := s.GrokDashboardKey(source)
	if q == nil {
		return s.client.Del(ctx, key).Err()
	}
	if !q.Current(time.Now()) {
		return fmt.Errorf("invalid Dashboard quota")
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	return s.client.SetArgs(ctx, key, raw, redis.SetArgs{ExpireAt: q.ResetAt}).Err()
}

// GrokDashboardQuotas loads each Web source once for the entire accounts page.
func (s *Store) GrokDashboardQuotas(ctx context.Context, sources map[int64]*Account) map[int64]GrokDashboardQuota {
	var keys []string
	var ids []int64
	for id, source := range sources {
		if source.ID == id {
			keys = append(keys, s.GrokDashboardKey(source))
			ids = append(ids, id)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	values, err := s.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil
	}
	out := make(map[int64]GrokDashboardQuota)
	now := time.Now()
	for i, value := range values {
		raw, ok := value.(string)
		var q GrokDashboardQuota
		if ok && json.Unmarshal([]byte(raw), &q) == nil && q.Current(now) {
			out[ids[i]] = q
		}
	}
	return out
}
