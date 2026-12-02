package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"orchids-api/internal/provider"
	"regexp"
	"strings"
	"time"

	"orchids-api/internal/accountpolicy"
	"orchids-api/internal/config"
	"orchids-api/internal/debug"
	apperrors "orchids-api/internal/errors"
	"orchids-api/internal/logutil"
	"orchids-api/internal/middleware"
	"orchids-api/internal/prompt"
	"orchids-api/internal/store"
	"orchids-api/internal/upstream"
	"orchids-api/internal/util"
)

type messageExecution struct {
	h                  *Handler
	r                  *http.Request
	cfg                *config.Config
	sh                 *streamHandler
	req                ClaudeRequest
	mappedModel        string
	targetChannel      string
	forcedChannel      string
	traceID            string
	conversationKey    string
	builtPrompt        string
	effort             string
	verboseDiagnostics bool
	gateNoTools        bool
	upstreamMessages   []prompt.Message
	effectiveTools     []any
	structured         *upstream.StructuredOutput
	logger             *debug.Logger
	apiClient          UpstreamClient
	currentAccount     *store.Account
	releaseClient      func()
	releaseAccountSlot func()
	failedAccountIDs   []int64
	failedAccountSet   map[int64]struct{}
	// blockedRefusal fingerprints the 403/404 this request last recorded on an
	// account (see sameRefusalOnAnotherAccount).
	blockedRefusal blockedRefusal
}

func (e *messageExecution) run() {
	maxRetries := min(max(e.cfg.MaxRetries, 0), config.GenerationMaxRetries)
	if spec, ok := provider.Lookup(e.targetChannel); ok && spec.SingleGenerationAttempt {
		maxRetries = 0
	}
	if e.targetChannel == "doubao" {
		maxRetries = min(maxRetries, 1)
		// An explicit dialog is pinned even on its first turn. A retry could
		// duplicate an accepted turn or silently start a competing history.
		if explicitConversationID(e.r, e.req) != "" {
			maxRetries = 0
		}
	}
	retryDelay := time.Duration(e.cfg.RetryDelay) * time.Millisecond
	retriesRemaining := maxRetries
	budgetCtx, attemptBudget := upstream.WithAttemptBudget(e.r.Context(), maxRetries+1)
	e.r = e.r.WithContext(budgetCtx)
	// sharedRefusalWaited includes probe sleeps and jitter for a refusal that
	// every account shares, bounded separately from maxRetries.
	var sharedRefusalWaited time.Duration

	// Publish the model this request resolved to, so the per-minute
	// aggregation can attribute the outcome to a model rather than only to a
	// channel. The middleware cannot read the body itself.
	e.r = e.r.WithContext(middleware.WithRequestModel(e.r.Context(), e.mappedModel))

	payloadMessages := e.upstreamMessages
	// The schema instruction is prepended rather than appended: a channel
	// that truncates a long system array keeps the shape the answer must
	// have, not the caller's prose behind it.
	payloadSystem := upstream.PrependSystemHint(e.req.System, e.structured.SystemHint())

	upstreamReq := upstream.UpstreamRequest{
		StreamToolDeltas:  e.req.Stream,
		ResponseFormat:    e.req.ResponseFormat,
		ResponseText:      e.req.ResponseText,
		Include:           e.req.Include,
		PromptCacheKey:    e.req.PromptCacheKey,
		ResponsesTools:    e.req.ResponsesTools,
		MaxTokens:         e.req.outputTokenLimit(),
		Temperature:       e.req.Temperature,
		TopP:              e.req.TopP,
		Stop:              e.req.stopSequences(),
		Prompt:            e.builtPrompt,
		Model:             e.mappedModel,
		Messages:          payloadMessages,
		System:            payloadSystem,
		Tools:             e.effectiveTools,
		ToolChoice:        e.req.ToolChoice,
		ParallelToolCalls: e.req.ParallelToolCalls,
		NoTools:           e.gateNoTools,
		ReasoningEffort:   e.effort,
		RequestID:         workBuddyConversationRequestID(e.r),
		ConversationID:    explicitConversationID(e.r, e.req),
		TraceID:           middleware.GetTraceID(e.r.Context()),
	}
	primaryHandler := func(msg upstream.SSEMessage) {
		e.sh.handleMessage(msg)
	}
	var attempt int
	attemptedAccounts := make(map[int64]struct{})
	for {
		if returned, _ := e.sh.terminalState(); returned {
			return
		}
		e.sh.resetRoundState()
		var err error
		upstreamReq.Attempt = attempt + 1
		accountID := int64(0)
		accountType, accountName := "", ""
		if e.currentAccount != nil {
			accountID, accountType, accountName = e.currentAccount.ID, e.currentAccount.AccountType, e.currentAccount.Name
			attemptedAccounts[accountID] = struct{}{}
		}
		if e.verboseDiagnostics {
			slog.Debug(
				"Calling upstream client",
				"trace_id", e.traceID,
				"attempt", upstreamReq.Attempt,
				"max_attempts", maxRetries+1,
				"channel", e.targetChannel,
				"model", e.mappedModel,
				"conversation_id", e.conversationKey,
				"account_id", accountID,
				"account_type", accountType,
				"account_name", accountName,
			)
			slog.Debug("Using SendRequestWithPayload")
		}

		callsBefore := attemptBudget.Used()
		callCtx := upstream.WithAttemptObserver(e.r.Context(), func(failed bool) {
			middleware.RecordUpstreamAttempt(e.r.Context(), accountID, failed)
		})
		err = e.apiClient.SendRequestWithPayload(callCtx, upstreamReq, primaryHandler, e.logger)
		// The same account id the diagnostics above reported, with or without
		// diagnostics enabled.
		if attemptBudget.Used() == callsBefore {
			middleware.RecordUpstreamAttempt(e.r.Context(), accountID, err != nil)
		}
		logutil.DebugIf(e.verboseDiagnostics, "Upstream client returned", "trace_id", e.traceID, "attempt", upstreamReq.Attempt, "error", err)

		if err == nil {
			e.sh.forceFinishIfMissing()
			logutil.DebugIf(e.verboseDiagnostics, "Upstream attempt completed", "trace_id", e.traceID, "attempt", upstreamReq.Attempt)
			break
		}
		// A provider may emit its authoritative finish frame and then observe a
		// transport cleanup error. Never reset terminal state and append a second
		// response in that case.
		if returned, failed := e.sh.terminalState(); returned {
			if failed {
				return
			}
			slog.Warn("Ignoring upstream error after terminal response", "trace_id", e.traceID, "attempt", upstreamReq.Attempt, "error", err)
			break
		}
		if e.r.Context().Err() != nil {
			category := cancellationCategory(e.r.Context())
			e.sh.reportRequestFailure("Request deadline or cancellation", category, apperrors.CategoryMessage(category), 0)
			return
		}
		if message, local := apperrors.LocalRequestMessage(err); local {
			e.sh.reportRequestFailure("Reporting local request validation failure", "request_validation", message, 0)
			return
		}
		errStr := err.Error()
		errClass := apperrors.ClassifyUpstreamError(errStr)
		retryAfter := upstreamRetryAfter(err)
		if e.sh.hasAnyOutput() {
			slog.Warn("Upstream failed after partial output, skip retry to avoid duplicated token billing", "trace_id", e.traceID, "attempt", upstreamReq.Attempt, "error", err)
			// Partial content is not a successful completion. Streaming responses
			// have already committed 200, so report the terminal failure in band;
			// non-streaming responses have committed nothing and can still return
			// the correct HTTP error without leaking the partial draft.
			e.sh.reportRequestFailure("Reporting upstream failure after partial output",
				errClass.Category, apperrors.PublicMessage(errStr), retryAfter)
			return
		}

		// Check for non-retriable errors
		slog.Error("Request error", "trace_id", e.traceID, "attempt", upstreamReq.Attempt, "error", err, "category", errClass.Category, "retryable", errClass.Retryable)
		// One decision for both questions this error raises: whether the
		// account keeps its place in the pool, and whether the request may be
		// retried. The scheduler reads the same policy, so a failure cannot be
		// "cooling down" for one entrance and "retryable" for the other.
		verdict := accountpolicy.Classify(e.currentAccount, err, e.req.Model)
		doubaoThrottle := e.targetChannel == "doubao" && errClass.Category == "rate_limit" && verdict.Scope == accountpolicy.ScopeAccount
		if doubaoThrottle && retryAfter == 0 {
			retryAfter = verdict.Cooldown
		}
		// The same refusal from a second account is about the request, not the
		// accounts: stop here rather than stamp the next one. Without this an
		// unrecognised request-scoped 403 walks the whole pool and empties it.
		if e.sameRefusalOnAnotherAccount(verdict, errStr) {
			slog.Error("Identical refusal from a second account; not marking further accounts",
				"trace_id", e.traceID, "status", verdict.Status, "category", errClass.Category)
			e.sh.reportRequestFailure("Reporting a refusal repeated across accounts",
				errClass.Category, apperrors.PublicMessage(errStr), retryAfter)
			return
		}
		// Mark the account status (auth-class errors are always marked,
		// whether or not they are retryable)
		if e.currentAccount != nil && e.h.loadBalancer != nil && e.h.loadBalancer.Store != nil {
			if verdict.Scope == accountpolicy.ScopeModel && verdict.Model != "" && verdict.Cooldown > 0 {
				// WorkBuddy code 6004 is a model-frequency limit. Persist only
				// that model's cooldown; applying an empty account status here
				// would either be skipped or accidentally clear unrelated state.
				// The verdict's kind travels with the deadline: the selection
				// layer cannot see this request, and has to know whether the
				// model is throttled or simply not covered by the plan.
				if persistErr := e.h.loadBalancer.Store.SetModelCooldown(e.r.Context(), e.currentAccount, verdict.Model, time.Now().Add(verdict.Cooldown), verdict.ModelCooldownKind); persistErr != nil {
					slog.Warn("persist model cooldown failed", "account_id", e.currentAccount.ID, "model", verdict.Model, "error", persistErr)
				} else {
					e.h.loadBalancer.InvalidateAccounts([]int64{e.currentAccount.ID})
				}
			} else if verdict.Status != "" {
				logutil.DebugIf(e.verboseDiagnostics, "标记账号状态", "account_id", e.currentAccount.ID, "status", verdict.Status, "scope", string(verdict.Scope), "category", errClass.Category)
				// Apply keeps the status and its operator-facing reason
				// together, so the account table can explain the cooldown.
				verdict.Apply(e.currentAccount)
				// WorkBuddy keeps a spent account in the pool for its free tier
				// only. When the upstream refuses that tier too — production
				// answers 14018 "Credits exhausted" for a zero-balance plan on a
				// confirmed free model — the tier is not available on this account
				// either, and every later request pays for the same upstream
				// rejection before switching. Scope the verdict to the model, so
				// the pool stops offering this account for it while the balance is
				// spent; the account keeps its free-only capability state.
				if verdict.Status == store.AccountStatusWorkBuddyQuotaExhausted &&
					provider.IsFreeModel("workbuddy", e.currentAccount, upstreamReq.Model) {
					// Hold the model out of this account until its plan resets, but
					// never past the cap below: the reset comes from the upstream's
					// wall clock, whose zone the gateway cannot verify, so a misread
					// boundary must not park a model for hours longer than the
					// refusal deserves.
					const freeTierMaxHold = 6 * time.Hour
					freeTierHold := freeTierMaxHold
					if reset := e.currentAccount.WorkBuddyQuota.ResetAt; reset.After(time.Now()) {
						if until := time.Until(reset); until < freeTierHold {
							freeTierHold = until
						}
					}
					slog.Warn("WorkBuddy free tier refused on a spent account; scoping the model out",
						"account_id", e.currentAccount.ID, "model", upstreamReq.Model, "hold", freeTierHold)
					store.RecordModelCooldownWithReason(e.currentAccount, upstreamReq.Model, time.Now().Add(freeTierHold), store.ModelCooldownUnavailable)
				}
				type verificationPark interface {
					error
					VerificationParkHandled() bool
				}
				if handled, ok := errors.AsType[verificationPark](err); !ok || !handled.VerificationParkHandled() {
					e.h.loadBalancer.PersistAppliedAccountStatus(e.r.Context(), e.currentAccount, "账号策略判定: "+verdict.Status)
				} else {
					e.h.loadBalancer.InvalidateAccounts([]int64{e.currentAccount.ID})
				}
			}
		}

		if !verdict.Retryable {
			slog.Error("Aborting retries for non-retriable error", "error", err, "category", errClass.Category)
			// A failure before any output is a failure, not an answer. The
			// raw upstream text goes to the log; the client gets the category.
			if errClass.Category == "canceled" {
				if e.r.Context().Err() != nil {
					e.sh.finishResponse("end_turn")
					return
				}
				e.sh.reportRequestFailure("Reporting unexpected upstream cancellation", "server", "Upstream request was canceled unexpectedly", 0)
				return
			}
			e.sh.reportRequestFailure("Reporting non-retriable upstream failure",
				errClass.Category, apperrors.PublicMessage(errStr), retryAfter)
			return
		}

		// Shared queues may clear later within the advertised retry window.
		// Use the bounded retry budget on the same account rather than handing
		// every caller an early 429 after a single short probe. Once exhausted,
		// the uncommitted response below still returns an honest HTTP 429.

		if e.r.Context().Err() != nil {
			e.sh.finishResponse("end_turn")
			return
		}
		if retriesRemaining <= 0 || attemptBudget.Remaining() <= 0 {
			if e.currentAccount != nil && e.h.loadBalancer != nil {
				slog.Error("Account request failed, max retries reached", "account", e.currentAccount.Name)
			}
			// Same rule as the non-retriable branch above: with nothing sent yet
			// this is a gateway failure, and the client sees it as one.
			e.sh.reportRequestFailure("Reporting that retries are exhausted",
				errClass.Category, apperrors.PublicMessage(errStr), retryAfter)
			return
		}
		if verdict.SwitchAccount && len(attemptedAccounts) >= config.MaxAccountSwitches {
			e.sh.reportRequestFailure("Reporting that the account attempt budget is exhausted",
				errClass.Category, apperrors.PublicMessage(errStr), retryAfter)
			return
		}
		retriesRemaining--
		slog.Warn(
			"Retrying upstream request without prior output",
			"trace_id", e.traceID,
			"attempt", upstreamReq.Attempt,
			"category", errClass.Category,
			"switch_account", verdict.SwitchAccount,
			"retries_remaining", retriesRemaining,
		)
		switched := false
		if verdict.SwitchAccount && e.currentAccount != nil && e.h.loadBalancer != nil {
			prevClient := e.apiClient
			prevAccount := e.currentAccount
			if _, ok := e.failedAccountSet[e.currentAccount.ID]; !ok {
				e.failedAccountSet[e.currentAccount.ID] = struct{}{}
				e.failedAccountIDs = append(e.failedAccountIDs, e.currentAccount.ID)
			}
			slog.Warn("Account request failed, switching account", "account", e.currentAccount.Name, "unsuccessful_attempts", len(e.failedAccountIDs))

			// Release the old account's connection count
			if e.releaseAccountSlot != nil {
				e.h.releaseTrackedAccount(e.releaseAccountSlot)
				e.releaseAccountSlot = nil
			}

			nextClient, nextAccount, releaseNext, nextAccountSlot, retryErr := e.h.acquireReservedAccountSelection(e.r.Context(), e.targetChannel, true, e.failedAccountIDs, upstreamReq.Model)
			if retryErr == nil {
				switched = nextAccount != nil && nextAccount.ID != prevAccount.ID
				previousRelease := e.releaseClient
				e.apiClient = nextClient
				e.currentAccount = nextAccount
				e.releaseClient = releaseNext
				e.releaseAccountSlot = nextAccountSlot
				previousRelease()
				if e.verboseDiagnostics {
					if e.currentAccount != nil {
						slog.Debug("Switched to account", "account", e.currentAccount.Name)
					} else {
						slog.Debug("Switched to default upstream config")
					}
				}
			} else {
				if shouldRetryCurrentAccountWhenNoAlternative(errClass.Category) && prevAccount != nil {
					reacquired, acquired := e.h.tryAcquireTrackedAccount(e.r.Context(), prevAccount)
					if !acquired {
						slog.Error("No account concurrency slot available for retry", "account_id", prevAccount.ID, "category", errClass.Category)
						e.sh.InjectNoAvailableAccountError(errStr, retryErr, retryAfter)
						e.sh.finishResponse("end_turn")
						return
					}
					e.apiClient = prevClient
					e.currentAccount = prevAccount
					e.releaseAccountSlot = reacquired
					slog.Warn(
						"No alternate accounts available; retrying current account",
						"trace_id", e.traceID,
						"attempt", upstreamReq.Attempt,
						"account_id", e.currentAccount.ID,
						"category", errClass.Category,
						"retry_error", retryErr,
					)
				} else {
					slog.Error("No more accounts available", "error", retryErr)
					e.sh.InjectNoAvailableAccountError(errStr, retryErr, retryAfter)
					e.sh.finishResponse("end_turn")
					return
				}
			}
		}
		retryDelayForAttempt := computeRetryDelay(retryDelay, attempt+1, errClass.Category)
		// A Doubao account's cooldown does not delay a healthy alternate.
		if !doubaoThrottle || !switched {
			retryDelayForAttempt = max(retryDelayForAttempt, upstreamRetryAfter(err))
		}
		sharedRefusal := isSharedUpstreamRefusalClass(errClass)
		// The probe interval must fit; jitter is capped by the remaining budget.
		refusalWait := time.Duration(0)
		if retryDelayForAttempt > 0 && sharedRefusal {
			refusalWait = sharedRefusalWait(retryDelayForAttempt, attempt+1)
		}
		waitBudget := e.cfg.RefusalWaitBudget()
		// A shared refusal is a gate on the upstream's side, not this account's
		// throttle, so the wait is spent on the same account and can repeat.
		// Bound the total by the shortest deadline in front of this process,
		// which is the edge proxy's origin timeout, not the caller's patience:
		// answering past the edge's limit does not give the caller the work,
		// it gives it a 520 from the edge.
		if sharedRefusal && (waitBudget == 0 || (refusalWait > 0 && !sharedRefusalWaitAllowedWithin(sharedRefusalWaited, refusalWait, waitBudget))) {
			slog.Warn("Shared upstream refusal exceeded the wait budget; answering now",
				"trace_id", e.traceID,
				"waited", sharedRefusalWaited,
				"next", refusalWait,
				"budget", waitBudget,
				"category", errClass.Category,
			)
			e.sh.reportRequestFailure("Reporting a shared refusal after the wait budget",
				errClass.Category, apperrors.PublicMessage(errStr), retryAfter)
			return
		}
		if refusalWait > 0 {
			retryDelayForAttempt = min(refusalWait+sharedRefusalJitter(refusalWait), waitBudget-sharedRefusalWaited)
		}
		if !util.RetryWaitFits(e.r.Context(), retryDelayForAttempt) {
			e.sh.reportRequestFailure("Retry wait cannot fit within the remaining request budget",
				errClass.Category, apperrors.PublicMessage(errStr), retryAfter)
			return
		}
		// Holding this account's concurrency slot through the wait starves the
		// pool: the slot is reserved for the whole request, so ten requests
		// waiting out a gate would occupy one account completely while the rest
		// of the pool idled. Release it for the wait and take it back before the
		// next attempt; if it is gone by then the account really is busy.
		slotReleasedForWait := false
		if retryDelayForAttempt > 0 && sharedRefusal && e.releaseAccountSlot != nil {
			e.h.releaseTrackedAccount(e.releaseAccountSlot)
			e.releaseAccountSlot = nil
			slotReleasedForWait = true
		}
		waitStarted := time.Now()
		waitCompleted := true
		if retryDelayForAttempt > 0 {
			waitCompleted = util.SleepWithContext(e.r.Context(), retryDelayForAttempt)
			debug.RecordWait(e.r.Context(), errClass.Category, retryDelayForAttempt, time.Since(waitStarted), !waitCompleted)
			middleware.RecordRetryWait(e.r.Context(), time.Since(waitStarted))
		}
		if !waitCompleted {
			category := cancellationCategory(e.r.Context())
			e.sh.reportRequestFailure("Request canceled during retry wait", category, apperrors.CategoryMessage(category), 0)
			return
		}
		if sharedRefusal {
			sharedRefusalWaited += retryDelayForAttempt
		}
		if slotReleasedForWait && e.currentAccount != nil {
			reacquired, acquired := e.h.tryAcquireTrackedAccount(e.r.Context(), e.currentAccount)
			if !acquired {
				// Another request took the slot while this one waited. Ending
				// here is the honest answer: the account is at its limit, and
				// retrying would either exceed that limit or make the caller
				// wait through a second gate.
				slog.Warn("Account became busy during a shared-refusal wait; ending the request",
					"trace_id", e.traceID, "account_id", e.currentAccount.ID, "account", e.currentAccount.Name)
				e.sh.reportRequestFailure("Reporting a busy pool after a shared-refusal wait",
					"rate_limit", apperrors.PoolBusyMessage, 0)
				return
			}
			e.releaseAccountSlot = reacquired
		}
		attempt++
	}
}

// cancellationCategory names why a request's context ended: a deadline the
// gateway applies is a timeout (504), anything else is the caller going away
// (499). The caller's disconnect used to be filed as "client" and logged as a
// 400, which read as a malformed request: a caller with a short timeout
// produced a run of 400s while its requests were still waiting upstream.
func cancellationCategory(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		return "timeout"
	}
	return "client_closed"
}

// blockedRefusal is one account-blocking refusal: its status, a fingerprint of
// its text with identifiers removed, and the account that received it.
type blockedRefusal struct {
	status      string
	fingerprint string
	accountID   int64
}

var refusalVolatile = regexp.MustCompile(`[0-9a-f]{8,}|\d+`)

// sameRefusalOnAnotherAccount reports whether verdict would block a second
// account with the refusal this request already blocked one account for, and
// records the refusal otherwise. A credential problem is per account and reads
// differently, or at least arrives on a later request; an identical 403/404 on
// two accounts within one request is the request's own.
func (e *messageExecution) sameRefusalOnAnotherAccount(verdict accountpolicy.Verdict, errStr string) bool {
	if verdict.Scope != accountpolicy.ScopeAccount || (verdict.Status != "403" && verdict.Status != "404") || e.currentAccount == nil {
		return false
	}
	text := strings.ToLower(errStr)
	if len(text) > 512 {
		text = text[:512]
	}
	current := blockedRefusal{
		status:      verdict.Status,
		fingerprint: refusalVolatile.ReplaceAllString(text, "#"),
		accountID:   e.currentAccount.ID,
	}
	previous := e.blockedRefusal
	e.blockedRefusal = current
	return previous.accountID != 0 && previous.accountID != current.accountID &&
		previous.status == current.status && previous.fingerprint == current.fingerprint
}
