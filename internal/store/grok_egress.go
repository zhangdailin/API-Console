package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// GrokEgressState holds only slot metadata. A lease coordinates scheduled,
// manual and recovery probes without keeping a transaction open during HTTP.
type GrokEgressState struct {
	Isolated   bool      `json:"isolated"`
	Next       time.Time `json:"nextProbe"`
	Last       time.Time `json:"lastProbe"`
	Class      string    `json:"class"`
	Reason     string    `json:"reason"`
	Soft       int       `json:"softStrikes"`
	Errors     int       `json:"errorStrikes"`
	Output     int64     `json:"outputTokens"`
	Reasoning  int64     `json:"reasoningTokens"`
	TPS        float64   `json:"tps"`
	Lease      string    `json:"lease,omitempty"`
	LeaseUntil time.Time `json:"leaseUntil"`
}

func (s *Store) GrokEgress(ctx context.Context, pool string) (map[string]GrokEgressState, error) {
	return readGrokEgress(ctx, s.client, s.prefix+"grok:egress:"+pool)
}

func readGrokEgress(ctx context.Context, c redis.Cmdable, key string) (map[string]GrokEgressState, error) {
	states := make(map[string]GrokEgressState)
	raw, err := c.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return states, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &states); err != nil {
		return nil, err
	}
	return states, nil
}

// Keep the whole pool under one WATCH so simultaneous failures cannot
// quarantine different nodes past the minimum healthy count.
func (s *Store) UpdateGrokEgress(ctx context.Context, pool string, change func(map[string]GrokEgressState) error) error {
	key := s.prefix + "grok:egress:" + pool
	for range 16 {
		err := s.client.Watch(ctx, func(tx *redis.Tx) error {
			states, err := readGrokEgress(ctx, tx, key)
			if err != nil {
				return err
			}
			if err = change(states); err != nil {
				return err
			}
			raw, err := json.Marshal(states)
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error { pipe.Set(ctx, key, raw, 0); return nil })
			return err
		}, key)
		if !errors.Is(err, redis.TxFailedErr) {
			return err
		}
	}
	return redis.TxFailedErr
}
