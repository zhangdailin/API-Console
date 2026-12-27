package grok

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"orchids-api/internal/responses"
	"orchids-api/internal/upstream"
)

type probeResult struct {
	Class     string  `json:"class"`
	Reason    string  `json:"reason"`
	Output    int64   `json:"outputTokens"`
	Reasoning int64   `json:"reasoningTokens"`
	TPS       float64 `json:"tps"`
}

func (h *Handler) probeExit(ctx context.Context, index int) probeResult {
	q := &h.quality
	model := q.guard.model
	client, err := q.proxyClient(h.configSnapshot(), index)
	if err != nil {
		return probeResult{Class: "error", Reason: "invalid_proxy"}
	}
	sess, err := h.openCLIAccountSession(ctx, nil, model)
	if err != nil {
		return probeResult{Class: "deferred", Reason: "no_account"}
	}
	defer sess.Close()
	// A single pinned request bypasses account switching, quality holds,
	// client response ownership and the ordinary inference journal.
	ctx, _ = upstream.WithAttemptBudget(withQualityClient(ctx, client), 1)
	payload := map[string]any{
		"model": model, "stream": true, "store": false, "max_output_tokens": 384,
		"input": []any{map[string]any{"role": "user", "content": "List the integers from 1 through 40 separated by spaces, then write QUALITY_OK alone on the final line."}},
	}
	if q.guard.thinking {
		payload["reasoning"] = map[string]any{"effort": "low"}
	}
	started := time.Now()
	resp, err := h.buildClient().doResponsesAt(ctx, sess.acc, "/responses", payload)
	if err != nil {
		switch upstreamStatus(err) {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusPaymentRequired:
			return probeResult{Class: "deferred", Reason: "account_unavailable"}
		}
		return probeResult{Class: "error", Reason: "request_failed"}
	}
	defer resp.Body.Close()
	return q.readProbe(resp.Body, started)
}

func (q *buildQuality) readProbe(body io.Reader, started time.Time) probeResult {
	var first time.Time
	var text strings.Builder
	var final *qualityResponse
	err := responses.ReadSSEBytes(io.LimitReader(body, qualityLimit), func(kind string, data []byte) error {
		var ev struct {
			Type, Delta string
			Response    *qualityResponse
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return err
		}
		if ev.Type != "" {
			kind = ev.Type
		}
		switch kind {
		case "response.output_text.delta", "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
			if first.IsZero() && ev.Delta != "" {
				first = time.Now()
			}
			if kind == "response.output_text.delta" {
				text.WriteString(ev.Delta)
			}
		case "response.completed":
			final = ev.Response
			return io.EOF
		case "error", "response.failed", "response.incomplete":
			return errors.New("probe incomplete")
		}
		return nil
	})
	if (err != nil && !errors.Is(err, io.EOF)) || final == nil || (final.Status != "" && final.Status != "completed") {
		return probeResult{Class: "error", Reason: "invalid_stream"}
	}
	output := int64(final.Usage.Output)
	reasoning := int64(final.Usage.Details.Reasoning)
	text.Reset()
	for _, item := range final.Output {
		if item.Type == "message" {
			for _, part := range item.Content {
				if part.Text != "" {
					text.WriteString(part.Text)
				}
			}
		}
	}
	duration := max(1, time.Since(started).Milliseconds())
	class, tps, window := q.speed.classify(output, reasoning, first.Sub(started).Milliseconds(), duration)
	result := probeResult{Class: "healthy", Reason: "within_threshold", Output: output, Reasoning: reasoning, TPS: tps}
	answer := strings.TrimSpace(text.String())
	marker := strings.TrimSpace(answer[strings.LastIndexByte(answer, '\n')+1:])
	switch {
	case marker != "QUALITY_OK":
		result.Class, result.Reason = "hard", "expected_marker_missing"
	case output < 32:
		result.Class, result.Reason = "soft", "insufficient_output_tokens"
	case q.guard.thinking && output >= 64 && reasoning <= 0:
		result.Class, result.Reason = "hard", "missing_thinking"
	case class == "buffered_burst":
		result.Class, result.Reason = "hard", class
	case q.speed.strict && window < q.speed.minMS:
		result.Class, result.Reason = "soft", "insufficient_generation_window"
	case class == "hard_tps":
		result.Class, result.Reason = "hard", class
	case class == "soft_tps":
		result.Class, result.Reason = "soft", class
	}
	if duration < 100 && result.Class != "hard" {
		result.Class = "healthy"
		result.Reason = "probe_window_too_short"
	}
	return result
}
