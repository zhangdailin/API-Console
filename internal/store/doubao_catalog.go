package store

import (
	"context"
	"errors"
	"maps"
	"time"
)

// DoubaoModelRoute is the account's selection from the official Web menu.
// ModelItemKey is distinct from the menu's item_id, which is often shared.
type DoubaoModelRoute struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	ModeID           string            `json:"mode_id"`
	ModelItemKey     string            `json:"model_item_key"`
	AgentMode        int               `json:"agent_mode"`
	ConversationMode string            `json:"conversation_mode"`
	ReasoningEffort  int               `json:"reasoning_effort"`
	DeepThink        int               `json:"deep_think,omitempty"`
	ExtraParams      map[string]string `json:"extra_params,omitempty"`
}

type DoubaoCatalogSnapshot struct {
	Models     []DoubaoModelRoute `json:"models"`
	ObservedAt time.Time          `json:"observed_at"`
	UserID     string             `json:"user_id"`
	Session    [32]byte           `json:"-"`
}

func (c *DoubaoCatalogSnapshot) clone() *DoubaoCatalogSnapshot {
	if c == nil {
		return nil
	}
	out := *c
	out.Models = make([]DoubaoModelRoute, len(c.Models))
	for n, model := range c.Models {
		out.Models[n] = model
		out.Models[n].ExtraParams = maps.Clone(model.ExtraParams)
	}
	return &out
}

// UpdateDoubaoCatalog replaces only the menu observed for the same session.
// Cookie rotations after this commit can still use the last confirmed menu.
func (s *Store) UpdateDoubaoCatalog(ctx context.Context, id int64, catalog *DoubaoCatalogSnapshot) error {
	if catalog == nil || len(catalog.Models) == 0 || catalog.ObservedAt.IsZero() || catalog.Session == ([32]byte{}) {
		return errors.New("invalid Doubao catalog snapshot")
	}
	return s.updateAccountAtomic(ctx, id, func(acc *Account) error {
		if acc.AccountType != "doubao" || !acc.Enabled || !AccountAuthActive(acc) ||
			acc.UserID != catalog.UserID || DoubaoSessionVersion(acc) != catalog.Session {
			return errors.New("Doubao account changed during model discovery")
		}
		if current := acc.DoubaoCatalog; current != nil && !catalog.ObservedAt.After(current.ObservedAt) {
			return errors.New("a newer Doubao model menu is already saved")
		}
		acc.DoubaoCatalog = catalog.clone()
		return nil
	}, true)
}
