package cline

import (
	"orchids-api/internal/provider"
	"strings"

	"encoding/json"
)

// Model is one row of the recommended-models feed.
type Model struct {
	BillingTier string `json:"billing_tier,omitempty"`
	// ID is the upstream identifier, and the public identifier this gateway
	// publishes: a client that saw it in /v1/models must be able to ask for it
	// by that name.
	ID string `json:"id"`
	// Name is the upstream display name.
	Name string `json:"name"`
	// Provider is the half before the first "/" — the vendor the upstream
	// routes the identifier to.
	Provider string `json:"provider"`
	// RequiresStream reports whether the upstream only serves this identifier
	// on the streaming endpoint. The feed distinguishes the two by whether the
	// identifier carries a ":".
	RequiresStream bool `json:"requires_stream"`
}

// catalogSnapshotRow is the stored form of one catalog entry.
//
// The snapshot is stored as one JSON object per row, matching the other
// observed-catalog channels: the whitelist alone would throw away what it was
// observed alongside.
type catalogSnapshotRow struct {
	ID             string `json:"id"`
	Name           string `json:"name,omitempty"`
	Provider       string `json:"provider,omitempty"`
	RequiresStream bool   `json:"requires_stream,omitempty"`
	BillingTier    string `json:"billing_tier,omitempty"`
}

type catalogEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Subscription models are admitted only after an authoritative plan read.
type catalogPayload struct {
	Free      []catalogEntry `json:"free"`
	ClinePass []catalogEntry `json:"clinePass"`
}

// parseCatalog selects the observed free tier and, for subscribers, Pass tier.
// The caller rejects an empty eligible catalog instead of inventing models.
func parseCatalog(raw []byte, paid bool) ([]Model, error) {
	var payload catalogPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	out := make([]Model, 0, len(payload.Free))
	seen := make(map[string]bool)
	appendTier := func(entries []catalogEntry, tier string) {
		for _, entry := range entries {
			id := strings.TrimSpace(entry.ID)
			key := strings.ToLower(id)
			if id == "" || seen[key] {
				continue
			}
			seen[key] = true
			provider := id
			if before, _, ok := strings.Cut(id, "/"); ok {
				provider = before
			}
			out = append(out, Model{
				BillingTier: tier,
				ID:          id,
				Name:        strings.TrimSpace(entry.Name),
				Provider:    provider,
				// The upstream serves a bare identifier only as a stream; an
				// identifier carrying ":" is a non-streaming variant.
				RequiresStream: !strings.Contains(id, ":"),
			})
		}
	}
	appendTier(payload.Free, "free")
	if paid {
		appendTier(payload.ClinePass, "paid")
	}
	return out, nil
}

func hasPaidPlan(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && !strings.EqualFold(name, freePlanName)
}

// A failed catalog read must not leave subscription rows routable after a
// confirmed plan expiry. Unmarked JSON rows are prior free-tier observations.
func catalogRowsForPlan(rows []string, plan string) []string {
	out := make([]string, 0, len(rows))
	for _, raw := range rows {
		var row catalogSnapshotRow
		if json.Unmarshal([]byte(raw), &row) != nil || row.ID == "" {
			continue
		}
		switch row.BillingTier {
		case "", "free":
		case "paid":
			if !hasPaidPlan(plan) {
				continue
			}
		default:
			continue
		}
		out = append(out, raw)
	}
	return out
}

// CatalogSnapshot projects the observed feed onto its stored form.
func CatalogSnapshot(models []Model) []string {
	return provider.EncodeSnapshotRows(models, func(model Model) (catalogSnapshotRow, bool) {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			return catalogSnapshotRow{}, false
		}
		return catalogSnapshotRow{
			ID:             id,
			Name:           strings.TrimSpace(model.Name),
			Provider:       strings.TrimSpace(model.Provider),
			RequiresStream: model.RequiresStream,
			BillingTier:    model.BillingTier,
		}, true
	})
}

// CatalogSupportsModel reports whether an account-scoped snapshot advertised
// the requested model. Matching is case-insensitive but returns no entitlement
// for an empty or unreadable snapshot.
func CatalogSupportsModel(rows []string, modelID string) bool {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return true
	}
	for _, row := range provider.DecodeSnapshotRows[catalogSnapshotRow](rows) {
		if strings.EqualFold(strings.TrimSpace(row.ID), modelID) {
			return true
		}
	}
	return false
}
