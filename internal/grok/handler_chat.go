package grok

import (
	"net/http"
	"orchids-api/internal/chatwire"
	"orchids-api/internal/config"
	"orchids-api/internal/grok/grokbase"
	"strings"
	"time"

	"orchids-api/internal/debug"
	"orchids-api/internal/logutil"
	"orchids-api/internal/middleware"
	"orchids-api/internal/store"
)

// Chat completions use the native Grok Build Responses bridge.

func (h *Handler) defaultChatStream() bool {
	return config.ChatDefaultStream
}

func (h *Handler) applyDefaultChatStream(req *chatwire.Request) {
	if req == nil || req.StreamProvided {
		return
	}
	req.Stream = h.defaultChatStream()
}

func (h *Handler) HandleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	if isWeb, handled := peekWebModel(w, r); handled {
		return
	} else if isWeb && h.web != nil {
		h.web.HandleChatCompletions(w, r)
		return
	}
	var req chatwire.Request
	if !decodeJSONBody(w, r, &req) {
		return
	}
	req.StartedAt = time.Now()
	req.SourceOperation = chatwire.SourceOperation(r.Context())
	verboseDiagnostics := logutil.VerboseDiagnosticsEnabled()
	debugLogSSE := h != nil && h.configSnapshot() != nil && h.configSnapshot().DebugLogSSE
	logger := debug.NewForContext(r.Context(), verboseDiagnostics, verboseDiagnostics && debugLogSSE)
	defer logger.Close()
	logger.LogIncomingRequest(req)
	req.Model = normalizeModelID(req.Model)
	// Publish the resolved model so the per-minute aggregation can attribute this
	// request to a model: the latency middleware cannot read the body itself.
	r = r.WithContext(middleware.WithRequestModel(r.Context(), req.Model))
	h.applyDefaultChatStream(&req)
	if err := normalizeBuildChatDocuments(req.Messages); err != nil {
		writeGrokUpstreamError(w, err)
		return
	}
	if err := req.Validate(); err != nil {
		writeGrokUpstreamError(w, err)
		return
	}
	if !requireAPIKeyModel(w, r, req.Model) {
		return
	}
	session := grokbase.SessionFromContext(r.Context())
	if session.Key == "" {
		session = grokbase.PrepareSession(r, req.Model, req.PromptCacheKey, req.Messages)
	}
	if session.Key != "" {
		req.PromptCacheKey = session.Key
		req.ReasoningReplay = session.Replay
		r = r.WithContext(grokbase.WithSession(r.Context(), session))
	}
	spec, ok := h.resolveConversationModel(r.Context(), req.Model)
	if !ok {
		writeGrokErrorCode(w, http.StatusNotFound, "model_not_found", grokbase.ModelNotFoundMessage(req.Model))
		return
	}
	if spec.AliasReasoningEffort != "" {
		effort := spec.AliasReasoningEffort
		req.ReasoningEffort = &effort
	}
	if err := h.ensureResolvedModelCapability(r.Context(), spec.ID, spec, store.CapabilityChat); err != nil {
		if strings.EqualFold(strings.TrimSpace(err.Error()), "model not found") {
			writeGrokErrorCode(w, http.StatusNotFound, "model_not_found", grokbase.ModelNotFoundMessage(req.Model))
			return
		}
		writeGrokError(w, http.StatusBadRequest, grokbase.ModelValidationMessage(req.Model, err))
		return
	}
	// The request's model travels on the context so account selection can skip an
	// account that is cooling down for this model only; the account's other models
	// stay in the pool.
	r = r.WithContext(requestModel.With(r.Context(), spec.ID))
	sess, err := h.openCLIAccountSession(r.Context(), nil, spec.UpstreamModel)
	if err != nil {
		writeGrokNoAccountError(w, err)
		return
	}
	defer sess.Close()
	h.serveNativeChat(withClientTurnIndex(r.Context(), r), w, &req, spec, sess, logger)
}

// debugHeaderMap renders a header set for the debug journal, redacting the
// credential-bearing entries.
func debugHeaderMap(headers http.Header) map[string]string {
	out := make(map[string]string, len(headers))
	for k, values := range headers {
		if grokbase.IsSensitiveUpstreamHeader(k) {
			out[k] = "[redacted]"
			continue
		}
		out[k] = strings.Join(values, ", ")
	}
	return out
}
