package doubao

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"orchids-api/internal/channel"
	"orchids-api/internal/config"
	"orchids-api/internal/provider"
	"orchids-api/internal/refreshqueue"
	"orchids-api/internal/store"
)

func init() { provider.Register(spec()) }

func spec() provider.Spec {
	return provider.Spec{
		ID: channel.Doubao,
		NewClient: func(acc *store.Account, cfg *config.Config, s *store.Store) provider.Client {
			return newClientWithStore(acc, cfg, s)
		},
		Capabilities: capabilities{},
		Catalog:      catalogPort(), Admin: adminPort(), Maintain: maintain, PublishModels: publishModels,
	}
}

type capabilities struct{}

func (capabilities) SupportsModel(acc *store.Account, id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "", ImageModel, ImageEditModel, VideoModel:
		return true
	}
	_, ok := findAccountModel(acc, id)
	return ok
}
func (capabilities) IsFreeModel(*store.Account, string) bool                        { return false }
func (capabilities) ContextWindows(*store.Account) (map[string]int, map[string]int) { return nil, nil }
func (capabilities) HonorsModelCooldown() bool                                      { return true }

func catalogPort() *provider.Catalog {
	return &provider.Catalog{
		Source: "doubao_web_menu", Kind: provider.CatalogAccountView,
		Eligible: func(acc *store.Account) bool {
			return store.AccountAuthActive(acc) && strings.TrimSpace(acc.ClientCookie) != ""
		},
		Observe: observeCatalog, LastKnown: catalogModels,
		Persist: func(ctx context.Context, s *store.Store, acc *store.Account) error {
			return s.UpdateDoubaoCatalog(ctx, acc.ID, acc.DoubaoCatalog)
		},
		ShapeRecord: shapeModelRecord, ProviderScope: routeProvider,
	}
}

func catalogModels(acc *store.Account) []provider.Model {
	menu := accountModelMenu(acc)
	rows := make([]provider.Model, 0, len(menu))
	for _, model := range menu {
		rows = append(rows, provider.Model{ID: model.ID, Name: model.Name, Provider: routeProvider, UpstreamModel: model.ModelItemKey})
	}
	return rows
}

func maintain(ctx context.Context, env provider.Env, acc *store.Account) {
	if acc == nil || env.Store == nil || !acc.DoubaoVerifiedAt.IsZero() && time.Since(acc.DoubaoVerifiedAt) < provider.HealthRefreshInterval {
		return
	}
	refreshqueue.WithLease(acc.ID, func() { maintainSession(ctx, env, acc) })
}

func maintainSession(ctx context.Context, env provider.Env, acc *store.Account) {
	client := newClientWithStore(acc, env.Config, env.Store)
	info, err := client.AccountInfo(ctx, client.jar())
	now := time.Now()
	if err != nil {
		info.reject(acc, now, err)
		if acc.DoubaoSessionUpdate != nil {
			if saveErr := env.Store.UpdateAccount(ctx, acc); saveErr != nil {
				slog.Warn("Doubao session verdict not saved", "account_id", acc.ID)
			}
		}
		slog.Warn("Doubao session health check failed", "account_id", acc.ID)
		return
	}
	info.apply(acc, now)
	if err := env.Store.UpdateAccount(ctx, acc); err != nil {
		slog.Warn("Doubao session observation not saved", "account_id", acc.ID)
		return
	}
	// Refresh the published routes too. Capabilities live on the model rows, so
	// a change to what the channel can do would otherwise stay invisible until
	// the next account verdict, which for a healthy account may never happen.
	_ = publishModels(ctx, env)
}
