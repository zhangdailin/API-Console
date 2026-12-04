package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"orchids-api/internal/config"
	"orchids-api/internal/testutil"
)

func TestEstimateRequestTokenBreakdown_SplitsSystemHistoryAndPrompt(t *testing.T) {
	t.Parallel()

	var req ClaudeRequest
	raw := []byte(`{
		"model": "claude-3-5-sonnet",
		"system": [{"type": "text", "text": "project context and constraints"}],
		"messages": [
			{"role": "user", "content": "earlier question"},
			{"role": "assistant", "content": "earlier reply"},
			{"role": "user", "content": "hello"}
		],
		"tools": [{
			"type": "function",
			"function": {
				"name": "Read",
				"parameters": {"type": "object"}
			}
		}]
	}`)
	testutil.NoError(t, json.Unmarshal(raw, &req))

	bd := estimateRequestTokenBreakdown(req)
	testutil.False(t, bd.SystemContextTokens <= 0, "expected system_context tokens > 0")
	testutil.False(t, bd.HistoryTokens <= 0, "expected history tokens > 0")
	testutil.False(t, bd.BasePromptTokens <= 0, "expected base prompt tokens > 0")
	testutil.False(t, bd.ToolsTokens <= 0, "expected tools tokens > 0")
	testutil.Equal(t, bd.Total, bd.BasePromptTokens+bd.SystemContextTokens+bd.HistoryTokens+bd.ToolsTokens)
}

func TestEstimateRequestTokenBreakdown_ProductionFallbackAlwaysPositive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  ClaudeRequest
	}{
		{name: "completely empty request", req: ClaudeRequest{}},
		{name: "only tools", req: ClaudeRequest{Tools: []any{map[string]any{"name": "Read"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := estimateRequestTokenBreakdown(tc.req)
			testutil.Falsef(t, got.Total < 1, "req=%+v: total=%d, want positive", tc.req, got.Total)
		})
	}
}

func TestHandleCountTokens_ReturnsBreakdown(t *testing.T) {
	t.Parallel()

	h := NewWithLoadBalancer(&config.Config{
		DebugEnabled:   false,
		RequestTimeout: 30,
	}, nil)

	reqBody := map[string]any{
		"model":    "claude-3-5-sonnet",
		"messages": []map[string]any{{"role": "user", "content": "What is dependency injection?"}},
		"tools": []map[string]any{
			{
				"type": "function",
				"function": map[string]any{
					"name":       "Read",
					"parameters": map[string]any{"type": "object"},
				},
			},
		},
	}
	raw, _ := json.Marshal(reqBody)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://x/v1/messages/count_tokens", bytes.NewReader(raw))

	h.HandleCountTokens(rec, req)
	testutil.Equal(t, rec.Code, http.StatusOK)

	var resp map[string]any
	testutil.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), "decode response: %v")
	v, ok := resp["input_tokens"].(float64)
	testutil.Falsef(t, !ok || v <= 0, "expected positive input_tokens, got %#v", resp["input_tokens"])
	_, ok = resp["prompt_profile"].(string)
	testutil.Falsef(t, !ok, "expected prompt_profile string, got %#v", resp["prompt_profile"])
	breakdown, ok := resp["breakdown"].(map[string]any)
	testutil.True(t, ok, "expected breakdown object, got %#v")
	required := []string{"base_prompt_tokens", "system_context_tokens", "history_tokens", "tools_tokens"}
	for _, key := range required {
		_, ok := breakdown[key].(float64)
		testutil.Falsef(t, !ok, "expected breakdown key %q as number, got %#v", key, breakdown[key])
	}
	toolsTokens, _ := breakdown["tools_tokens"].(float64)
	testutil.Falsef(t, toolsTokens <= 0, "expected positive tools_tokens, got %#v", breakdown["tools_tokens"])
}
