package grok

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"orchids-api/internal/accountpolicy"
	"orchids-api/internal/grok/grokbase"
	"orchids-api/internal/grok/ratelimit"
	"orchids-api/internal/loadbalancer"
	"orchids-api/internal/store"
)

func (h *Handler) cliBaseURL() string {
	if h != nil && h.configSnapshot() != nil {
		return h.configSnapshot().GrokCLIBaseURLOrDefault()
	}
	return defaultCLIBaseURL
}

func (h *Handler) cliHeaders(acc *store.Account, token string) http.Header {
	if h == nil || h.buildClient() == nil {
		return nil
	}
	return h.buildClient().cliHeaders(acc, token)
}

// doCLIWithAutoSwitchAt issues a CLI request, switching to another OAuth account
// on transient failures (401 after refresh, 5xx) while treating team-level 429
// as shared (no switch).
func (h *Handler) doCLIWithAutoSwitchAt(ctx context.Context, sess *chatAccountSession, payload map[string]any, modelID, path string) (*http.Response, error) {
	if sess == nil || sess.acc == nil {
		return nil, fmt.Errorf("empty cli chat session")
	}
	if h == nil || h.buildClient() == nil {
		return nil, fmt.Errorf("grok cli client not configured")
	}
	immutable, err := cloneBuildPayload(payload)
	if err != nil {
		return nil, err
	}
	prepare := func() error { return prepareBuildPayload(immutable, payload, sess.acc, modelID) }
	if err := prepare(); err != nil {
		return nil, err
	}
	ctx = grokbase.WithReasoningDiagnostics(ctx, payload)
	return h.retryWithAccountSwitch(ctx, sess, 1500*time.Millisecond,
		func() (*http.Response, error) { return h.buildClient().doResponsesAt(ctx, sess.acc, path, payload) },
		func(used []int64) (*chatAccountSession, error) { return h.openCLIAccountSession(ctx, used, modelID) }, prepare, 0, nil)
}

func (h *Handler) openCLIAccountSessionByID(ctx context.Context, accountID int64, modelID string) (*chatAccountSession, error) {
	if h == nil || h.lb == nil || h.lb.Store == nil || accountID == 0 {
		return nil, fmt.Errorf("stored response account is unavailable")
	}
	acc, err := h.lb.Store.GetAccount(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("stored response account is unavailable: %w", err)
	}
	holds, err := h.qualityHolds(ctx, []int64{accountID})
	if err != nil {
		return nil, err
	}
	if acc == nil || time.Now().Before(holds[accountID].Until) || !acc.Enabled || !accountpolicy.IsGrokAccount(acc) || !AccountSupportsModel(acc, modelID) || !h.routeAllowsAccount(ctx, modelID, acc.ID) || !requestModel.Allows(ctx, acc) || accountpolicy.AccountHeld(acc, time.Now()) || !h.accountCapacityAvailable(acc) {
		return nil, fmt.Errorf("stored response account is unavailable")
	}
	token := strings.TrimSpace(acc.OAuthAccessToken)
	if token == "" {
		token = strings.TrimSpace(acc.OAuthRefreshToken)
	}
	if token == "" {
		return nil, fmt.Errorf("stored response account token is empty")
	}
	if err := scopedRateLimitCooldown(withRateLimitAccount(ctx, acc), ProviderBuild, token, modelID); err != nil {
		return nil, err
	}
	release, reserved := h.reserveAccount(ctx, acc)
	if !reserved {
		return nil, fmt.Errorf("stored response account is at its concurrency limit")
	}
	return &chatAccountSession{acc: acc, token: token, release: release}, nil
}

// openCLIAccountSession selects the next available Build CLI OAuth account.
func (h *Handler) openCLIAccountSession(ctx context.Context, excludeIDs []int64, modelID string) (*chatAccountSession, error) {
	if h == nil || h.lb == nil {
		return nil, fmt.Errorf("load balancer not configured")
	}
	// The model travels on the context so the pool filters every provider with one
	// rule; a caller that already set it (the responses handler) is not overridden
	// because the value is identical.
	ctx = requestModel.With(ctx, modelID)
	if pinnedID := h.affinity.Account(ctx, h.affinityStore(), ProviderBuild); pinnedID != 0 && !slices.Contains(excludeIDs, pinnedID) {
		if pinned, err := h.openCLIAccountSessionByID(ctx, pinnedID, modelID); err == nil {
			if grokbase.AccountAffinityUsable(pinned.acc) {
				return pinned, nil
			}
			pinned.Close()
		}
	}
	snapshot := &ratelimit.Snapshot{}
	var holds map[int64]store.GrokQualityState
	prepare := func(accounts []*store.Account) error {
		var queries []ratelimit.Query
		ids := make([]int64, 0, len(accounts))
		for _, acc := range accounts {
			if acc == nil || slices.Contains(excludeIDs, acc.ID) || !accountpolicy.IsGrokAccount(acc) || !AccountSupportsModel(acc, modelID) || !requestModel.Allows(ctx, acc) {
				continue
			}
			ids = append(ids, acc.ID)
			queries = append(queries, cooldownQueries(ctx, acc, modelID)...)
		}
		var err error
		holds, err = h.qualityHolds(ctx, ids)
		if err != nil {
			return err
		}
		return snapshot.Prepare(ctx, queries)
	}
	match := func(acc *store.Account) error {
		// A model this credential is cooling down for must not be retried on the
		// same account; the account's other models stay eligible. The pool gets the
		// generic reason here: grok holds a model for its own windows (a free-usage
		// window, an inference cap), and naming those as "the plan does not cover
		// the model" would describe them worse than the existing wording does.
		if acc == nil || time.Now().Before(holds[acc.ID].Until) || !accountpolicy.IsGrokAccount(acc) || !AccountSupportsModel(acc, modelID) {
			return loadbalancer.ErrAccountNotEligible
		}
		if !requestModel.Allows(ctx, acc) || !h.routeAllowsAccount(ctx, modelID, acc.ID) {
			return loadbalancer.ErrAccountNotEligible
		}
		// Sibling accounts can look healthy while their shared team is cooling
		// down. Skip them before they consume the request's attempt budget.
		if cooldownError(snapshot.Check(ctx, cooldownQueries(ctx, acc, modelID))) != nil {
			return loadbalancer.ErrModelThrottled
		}
		return nil
	}
	acc, err := h.lb.GetNextAccountWithPreparedFilter(ctx, excludeIDs, "grok", h.connTrackerSnapshot(), loadbalancer.PreparedAccountFilter{Prepare: prepare, Match: match})
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(acc.OAuthAccessToken)
	if token == "" {
		token = strings.TrimSpace(acc.OAuthRefreshToken)
	}
	if token == "" {
		return nil, fmt.Errorf("grok cli account token is empty")
	}
	h.affinity.Bind(ctx, h.affinityStore(), ProviderBuild, acc.ID)
	release, reserved := h.reserveAccount(ctx, acc)
	if !reserved {
		return h.openCLIAccountSession(ctx, append(excludeIDs, acc.ID), modelID)
	}
	return &chatAccountSession{
		acc:     acc,
		token:   token,
		release: release,
	}, nil
}

func (h *Handler) qualityHolds(ctx context.Context, ids []int64) (map[int64]store.GrokQualityState, error) {
	if h.quality.mode != "retry" || !h.quality.cooldown || h.affinityStore() == nil {
		return nil, nil
	}
	return h.affinityStore().GrokQualityStates(ctx, ids)
}
