package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// GrokQualityState is separate from OAuth and quota data so ordinary account
// saves cannot erase a strike and quality holds never overwrite quota resets.
type GrokQualityState struct {
	Until          time.Time `json:"until"`
	StrikeAt       time.Time `json:"strike_at"`
	ThinkingStrike bool      `json:"thinking_strike"`
	Reason         string    `json:"reason"`
}

type GrokQualityPolicy struct {
	Cooldown, IdleCooldown      time.Duration
	Started                     time.Time
	DisableRepeat, DisableFirst bool
}

func (s *Store) qualityKey(id int64) string { return s.accountsKey(id) + ":grok-quality" }

// A nil list is the admin snapshot. Selection always supplies explicit IDs.
func (s *Store) GrokQualityStates(ctx context.Context, ids []int64) (map[int64]GrokQualityState, error) {
	if ids == nil {
		var err error
		ids, err = s.client.Do(ctx, "SMEMBERS", s.accountsIDsKey()).Int64Slice()
		if err != nil {
			return nil, err
		}
	}
	states := make(map[int64]GrokQualityState)
	if len(ids) == 0 {
		return states, nil
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = s.qualityKey(id)
	}
	values, err := s.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, val := range values {
		if raw, ok := val.(string); ok {
			var state GrokQualityState
			if err := json.Unmarshal([]byte(raw), &state); err != nil {
				return nil, err
			}
			states[ids[i]] = state
		}
	}
	return states, nil
}

func (s *Store) ClearGrokQuality(ctx context.Context, id int64) error {
	return s.client.Del(ctx, s.qualityKey(id)).Err()
}

// ApplyGrokQuality commits a strike or disables the account in the same CAS.
// An overlapping request started before the first penalty cannot count twice.
func (s *Store) ApplyGrokQuality(ctx context.Context, observed *Account, reason string, policy GrokQualityPolicy, now time.Time) (bool, error) {
	key := s.qualityKey(observed.ID)
	disabled := false
	err := s.updateAccountAndRelated(ctx, observed.ID, true, []string{key}, func(a *Account, tx *redis.Tx) (func(redis.Pipeliner), error) {
		disabled = false
		if !a.Enabled || !sameCooldownCredential(a, observed) {
			return nil, errAccountUnchanged
		}
		var state GrokQualityState
		data, err := tx.Get(ctx, key).Bytes()
		if err == nil {
			if err := json.Unmarshal(data, &state); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, redis.Nil) {
			return nil, err
		}
		switch reason {
		case "soft_tps", "hard_tps", "buffered_burst":
			if !policy.DisableFirst {
				return nil, errAccountUnchanged
			}
			disabled = true
		case "empty_stream":
			if policy.IdleCooldown <= 0 || now.Before(state.Until) {
				return nil, errAccountUnchanged
			}
			state.Until = now.Add(policy.IdleCooldown)
		case "missing_reasoning", "suspect_encrypted", "reasoning_burst":
			if now.Before(state.Until) || !policy.Started.IsZero() && policy.Started.Before(state.StrikeAt) {
				return nil, errAccountUnchanged
			}
			state.StrikeAt = now
			disabled = policy.DisableFirst || policy.DisableRepeat && state.ThinkingStrike
			state.ThinkingStrike = policy.DisableRepeat
			if policy.Cooldown > 0 {
				state.Until = now.Add(policy.Cooldown)
			}
		default:
			return nil, errAccountUnchanged
		}
		if disabled {
			a.Enabled = false
			a.StatusMessage = "Disabled by Grok quality guard: " + reason
			return func(pipe redis.Pipeliner) { pipe.Del(ctx, key) }, nil
		}
		state.Reason = reason
		raw, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		return func(pipe redis.Pipeliner) { pipe.Set(ctx, key, raw, 0) }, nil
	})
	return disabled && err == nil, err
}
