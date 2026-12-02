package doubao

import (
	"context"
	"strings"
	"time"

	"orchids-api/internal/provider"
	"orchids-api/internal/store"
)

const observationTTL = 24 * time.Hour

func publishModels(ctx context.Context, env provider.Env) error {
	if env.Store == nil {
		return nil
	}
	accounts, err := env.Store.GetEnabledAccounts(ctx)
	if err != nil {
		return err
	}
	rows := publishedModels(accounts, time.Now())
	// Account health refreshes cannot prove that a catalog route disappeared.
	if len(rows) != 0 {
		_, err = env.Store.ReconcileDiscoveredModels(ctx, "doubao", rows, store.ModelReconcileOptions{})
	}
	return err
}

// publishedModels bootstraps existing aliases until the first menu is saved.
// Only the catalog refresh can publish or prune account-specific routes.
func publishedModels(accounts []*store.Account, now time.Time) []*store.Model {
	verified := false
	for _, acc := range accounts {
		if !store.AccountAuthActive(acc) || !strings.EqualFold(acc.AccountType, "doubao") || strings.TrimSpace(acc.ClientCookie) == "" {
			continue
		}
		if len(accountModelMenu(acc)) != 0 {
			return nil
		}
		if !acc.DoubaoVerifiedAt.IsZero() && now.Sub(acc.DoubaoVerifiedAt) < observationTTL {
			verified = true
		}
	}
	if !verified {
		return nil
	}
	rows := make([]*store.Model, 0, len(models))
	for index, model := range models {
		row := &store.Model{
			Channel: "doubao", ModelID: model.ID, Name: model.Name, Verified: true,
			Status: store.ModelStatusAvailable, SortOrder: index, Provider: routeProvider, UpstreamModel: model.ModelItemKey,
		}
		shapeModelRecord(row)
		rows = append(rows, row)
	}
	return rows
}

func shapeModelRecord(row *store.Model) {
	row.Capabilities = []string{store.CapabilityChat}
	if _, legacy := FindModel(row.ModelID); legacy {
		row.Capabilities = append(row.Capabilities, store.CapabilityImage)
	}
}
