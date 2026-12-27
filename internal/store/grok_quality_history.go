package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const GrokHistoryRetention = 7 * 24 * time.Hour

// GrokQualityEvent is an attempt, not a billable request. Only routing labels
// and numeric evidence belong here; never persist upstream bodies or proxy URLs.
type GrokQualityEvent struct {
	ID          string    `json:"id,omitempty"`
	RequestID   string    `json:"requestId"`
	Attempt     int       `json:"attempt"`
	AccountID   int64     `json:"accountId,string"`
	AccountName string    `json:"accountName"`
	Node        string    `json:"nodeName"`
	Model       string    `json:"model"`
	Reason      string    `json:"reason,omitempty"`
	Output      int64     `json:"outputTokens"`
	Reasoning   int64     `json:"reasoningTokens"`
	FirstMS     int64     `json:"firstTokenMs"`
	TotalMS     int64     `json:"durationMs"`
	CreatedAt   time.Time `json:"createdAt"`
}

func (s *Store) qualityHistoryKey() string { return s.prefix + "grok:quality:events" }

func (s *Store) AppendGrokQuality(ctx context.Context, event GrokQualityEvent) error {
	key := s.qualityHistoryKey()
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	pipe := s.client.TxPipeline()
	pipe.XAdd(ctx, &redis.XAddArgs{Stream: key, Values: map[string]any{"sample": data}})
	pipe.XTrimMinID(ctx, key, strconv.FormatInt(time.Now().Add(-GrokHistoryRetention).UnixMilli(), 10)+"-0")
	pipe.Expire(ctx, key, GrokHistoryRetention)
	_, err = pipe.Exec(ctx)
	return err
}

// Scan newest first without loading a week of samples into memory. The
// exclusive cursor prevents concurrent appends from shifting page offsets.
func (s *Store) WalkGrokQuality(ctx context.Context, start, end time.Time, visit func(GrokQualityEvent)) error {
	lo := strconv.FormatInt(start.UnixMilli(), 10) + "-0"
	hi := strconv.FormatInt(end.UnixMilli(), 10) + "-18446744073709551615"
	const batch = 512
	for {
		rows, err := s.client.XRevRangeN(ctx, s.qualityHistoryKey(), hi, lo, batch).Result()
		if err != nil {
			return err
		}
		for _, row := range rows {
			raw, _ := row.Values["sample"].(string)
			var event GrokQualityEvent
			if err := json.Unmarshal([]byte(raw), &event); err != nil {
				return err
			}
			if event.CreatedAt.Before(start) || !event.CreatedAt.Before(end) {
				continue
			}
			event.ID = row.ID
			visit(event)
		}
		if len(rows) < batch {
			return nil
		}
		hi = "(" + rows[len(rows)-1].ID
	}
}

type QualityAccountInfo struct {
	Name, Email string
	Enabled     bool
}

// Fetch current account status only for matching IDs, without publishing credentials.
func (s *Store) QualityAccountInfo(ctx context.Context, ids []string) (map[int64]QualityAccountInfo, error) {
	result := make(map[int64]QualityAccountInfo, len(ids))
	for len(ids) > 0 {
		n := min(len(ids), 256)
		accounts, err := s.getAccountsByIDs(ctx, ids[:n], false)
		if err != nil {
			return nil, err
		}
		for _, a := range accounts {
			result[a.ID] = QualityAccountInfo{a.Name, a.Email, a.Enabled}
		}
		ids = ids[n:]
	}
	return result, nil
}
