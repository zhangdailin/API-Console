package store

import (
	"context"
	"errors"
	"fmt"

	"orchids-api/internal/auth"
)

var ErrConfigConflict = errors.New("configuration changed concurrently")

// CompareAndSaveConfig compares the exact Redis preimage and, for browser
// requests, rechecks the session generation in the same transaction.
func (s *Store) CompareAndSaveConfig(ctx context.Context, previous, value, session string) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("atomic configuration save unavailable")
	}
	keys := []string{auth.AdminConfigSettingKey(s.prefix), auth.AdminSessionGenerationKey(s.prefix)}
	if session != "" {
		keys = append(keys, auth.AdminSessionKey(s.prefix, session))
	}
	result, err := saveConfigWithSessionRevocationScript.Run(ctx, s.client, keys, value, previous).Int()
	if err == nil && result != 1 {
		return ErrConfigConflict
	}
	return err
}
