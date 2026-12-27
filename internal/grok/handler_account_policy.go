package grok

import (
	"context"
	"errors"
	"net/http"
	"orchids-api/internal/grok/grokbase"
	"orchids-api/internal/grok/ratelimit"
	"orchids-api/internal/store"
	"strings"
	"time"
)

const requestModel grokbase.ModelScope = ProviderBuild

func (h *Handler) accountCapacityAvailable(acc *store.Account) bool {
	return grokbase.AccountCapacityAvailable(h.connTrackerSnapshot(), acc)
}

func (h *Handler) reserveAccount(ctx context.Context, acc *store.Account) (func(), bool) {
	var base *grokbase.AccountTracker
	if h != nil {
		base = h.base
	}
	return base.Reserve(ctx, h.connTrackerSnapshot(), acc)
}

func (h *Handler) markAccountStatus(ctx context.Context, acc *store.Account, err error) {
	// A content refusal or a client-version demand says nothing about the credential.
	if _, requestFailure := grokRequestFailure(err); requestFailure {
		return
	}
	// Invalid parameters and missing resources are request errors, not evidence
	// that the credential is unusable. Do not poison account routing with them.
	status := upstreamStatus(err)
	if grokbase.RequestErrorOnly(status) {
		return
	}
	// Only a refused refresh grant retires the stored credential. A 401 from a
	// misconfigured client or an unexplained refusal used to wipe the tokens
	// too, which turned one bad configuration into a re-login for every account.
	if IsCLIPermanentOAuthError(err) && acc != nil {
		acc.OAuthAccessToken = ""
		acc.OAuthRefreshToken = ""
		acc.OAuthExpiresAt = time.Time{}
	}
	if acc == nil {
		return
	}
	var message string
	if err != nil {
		message = err.Error()
	}
	provider := ProviderBuild
	modelOnly := grokbase.ApplyAccountHold(ctx, h.affinityStore(), acc, status, message, requestModel.From(ctx), func() string {
		return provider + ":" + rateLimitIdentity(withRateLimitAccount(ctx, acc), "")
	})
	h.affinity.Unbind(ctx, h.affinityStore(), provider, acc.ID)
	if !modelOnly {
		h.base.MarkAccountStatus(ctx, acc, err)
	}
}

func (h *Handler) routeAllowsAccount(ctx context.Context, modelID string, accountID int64) bool {
	return grokbase.RouteAllowsAccount(ctx, h.affinityStore(), normalizeModelID(modelID), accountID)
}

func (s *chatAccountSession) Close() {
	if s == nil || s.release == nil {
		return
	}
	s.release()
	s.release = nil
}

func markAllGrokAccountStatuses(err error) bool {
	if err == nil {
		return false
	}
	if _, requestFailure := grokRequestFailure(err); requestFailure {
		return false
	}
	// Shared team rate limits and preflight cooldowns are not account failures.
	if isSharedGrokRateLimitError(err) {
		return false
	}
	var oauthErr *cliOAuthError
	if errors.As(err, &oauthErr) && oauthErr.status == http.StatusUnauthorized {
		return true
	}
	// A generic 403 must not mark the account; only explicit account blocks do.
	return !(ClassifyUpstreamError(err) == UpstreamErrorGenericForbidden)
}

func shouldSwitchGrokAccount(err error) bool {
	if errors.Is(err, errQualityExhausted) || errors.Is(err, errQualityEmpty) {
		return false
	}
	if err == nil {
		return false
	}
	var oauthErr *cliOAuthError
	if errors.As(err, &oauthErr) && oauthErr.status == http.StatusUnauthorized {
		return true
	}
	// Response-aware classification: only an explicit account block switches
	// accounts. A generic 403 (feature/plan/permission) is not an account
	// failure.
	switch ClassifyUpstreamError(err) {
	case UpstreamErrorAccountBlock:
		return true
	case UpstreamErrorGenericForbidden, UpstreamErrorContentRefusal, UpstreamErrorUpgradeRequired:
		return false
	}
	return grokbase.TransientAccountFailure(upstreamStatus(err), err.Error(), isSharedGrokRateLimitError(err))
}

func isSharedGrokRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[*syntheticCooldownError](err); ok {
		return true
	}
	lower := strings.ToLower(err.Error())
	if upstreamStatus(err) != http.StatusTooManyRequests && !strings.Contains(lower, "too many requests") {
		return false
	}
	// Only a parsed Team+Model response is shared. A bare 429/"too many
	// requests" is account-scoped and must cool the selected account;
	// treating it as shared left every account looking healthy while requests
	// repeatedly rotated through a pool of throttled credentials.
	if ratelimit.ParseMetadata([]byte(err.Error())) != nil {
		return true
	}
	return false
}

func upstreamHTTPResponseStatus(err error) int {
	if status := upstreamStatus(err); status >= 400 && status <= 599 {
		return status
	}
	return http.StatusBadGateway
}
