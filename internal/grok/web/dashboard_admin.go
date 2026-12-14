package web

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"orchids-api/internal/grok/grokbase"
	"orchids-api/internal/httpserver"
	"orchids-api/internal/store"
)

// HandleDashboardSync reads the shared weekly allowance independently of SSO
// verification. A failed management request is never an auth or routing verdict.
func (h *Handler) HandleDashboardSync(w http.ResponseWriter, r *http.Request) {
	if !httpserver.RequireMethod(w, r, http.MethodPost) {
		return
	}
	if h == nil || h.lb == nil || h.lb.Store == nil {
		httpserver.WriteError(w, http.StatusServiceUnavailable, "store not configured")
		return
	}
	raw, err := httpserver.ReadJSONBodyLimit(w, r, 1<<20)
	if err != nil {
		return
	}
	var req ssoAccountsRequest
	if json.Unmarshal(raw, &req) != nil || len(req.AccountIDs) == 0 || len(req.AccountIDs) > maxSSOImportTokens {
		httpserver.WriteError(w, http.StatusBadRequest, "select Grok accounts to sync")
		return
	}
	st := h.lb.Store
	accounts, err := st.ListAccounts(r.Context())
	if err != nil {
		httpserver.WriteError(w, http.StatusServiceUnavailable, "failed to list accounts")
		return
	}
	sources := store.GrokDashboardSources(accounts)
	var selected []*store.Account
	var unavailable []ssoAccountResult
	seen := make(map[int64]bool)
	for _, id := range req.AccountIDs {
		source := sources[id]
		if source == nil {
			unavailable = append(unavailable, ssoAccountResult{AccountID: id, Error: "No unique linked Web account. Refresh the account identities first."})
			continue
		}
		if !seen[source.ID] {
			seen[source.ID] = true
			selected = append(selected, source)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	results := grokbase.MapAccounts(ctx, selected, ssoRefreshWorkers, func(source *store.Account) ssoAccountResult {
		result := ssoAccountResult{AccountID: source.ID}
		if !source.Enabled || !store.AccountAuthActive(source) || SSOToken(source) == "" {
			result.Error = "Web login is unavailable"
			return result
		}
		_, err, _ := h.dashboardSync.Do(st.GrokDashboardKey(source), func() (any, error) {
			q, err := h.webClient().fetchDashboardQuota(ctx, SSOToken(source), source.UserID)
			if err != nil {
				if ctx.Err() == nil {
					if clearErr := st.SaveGrokDashboard(ctx, source, nil); clearErr != nil {
						return nil, clearErr
					}
				}
				return nil, err
			}
			return nil, st.SaveGrokDashboard(ctx, source, &q)
		})
		result.Success = err == nil
		if err != nil {
			result.Error = "Could not sync personal weekly Dashboard quota"
		}
		return result
	}, func(a *store.Account, _ error) ssoAccountResult {
		return ssoAccountResult{AccountID: a.ID, Error: "Dashboard sync interrupted"}
	})
	grokbase.WriteAccountBatch(w, append(results, unavailable...), func(result ssoAccountResult) bool { return result.Success })
}
