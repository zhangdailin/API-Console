package chatwire

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRequestUnmarshalJSONPreservesControlsAndOverrides(t *testing.T) {
	started := time.Unix(1700000000, 0)
	req := Request{
		StartedAt:       started,
		SourceOperation: "chat",
	}
	raw := []byte(`{
		"model": "grok-4",
		"messages": [{"role": "user", "content": "hi"}],
		"stream": "true",
		"max_tokens": 128,
		"max_completion_tokens": 512,
		"user": "user-42",
		"stop": "END",
		"prompt_cache_key": "  cache-1  ",
		"web_search_options": {"search_context_size": "medium"},
		"service_tier": "flex",
		"parallel_tool_calls": true
	}`)
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !req.Stream || !req.StreamProvided {
		t.Fatalf("expected stream=true and StreamProvided=true, got %v / %v", req.Stream, req.StreamProvided)
	}
	if req.MaxTokens == nil || *req.MaxTokens != 512 {
		t.Fatalf("expected max_completion_tokens to override max_tokens to 512, got %v", req.MaxTokens)
	}
	if req.SafetyIdentifier != "user-42" {
		t.Fatalf("expected user fallback to SafetyIdentifier, got %q", req.SafetyIdentifier)
	}
	if req.PromptCacheKey != "cache-1" {
		t.Fatalf("expected trimmed PromptCacheKey, got %q", req.PromptCacheKey)
	}
	if req.ServiceTier != "flex" {
		t.Fatalf("expected service_tier=flex, got %q", req.ServiceTier)
	}
	if req.WebSearchOptions["search_context_size"] != "medium" {
		t.Fatalf("expected web_search_options preserved, got %#v", req.WebSearchOptions)
	}
	if req.ParallelToolCalls == nil || !*req.ParallelToolCalls {
		t.Fatalf("expected parallel_tool_calls=true, got %v", req.ParallelToolCalls)
	}
	if len(req.Stop) != 1 || req.Stop[0] != "END" {
		t.Fatalf("expected stop=[END], got %v", req.Stop)
	}
	if !req.StartedAt.Equal(started) || req.SourceOperation != "chat" {
		t.Fatalf("expected json:\"-\" fields preserved, got %v / %q", req.StartedAt, req.SourceOperation)
	}
}

func TestRequestUnmarshalJSONDoesNotMutateOnInvalidScalar(t *testing.T) {
	req := Request{Model: "keep-me"}
	err := json.Unmarshal([]byte(`{"model":"overwrite","temperature":"not-a-float"}`), &req)
	if err == nil {
		t.Fatal("expected invalid temperature error")
	}
	if req.Model != "keep-me" {
		t.Fatalf("expected receiver unchanged on decode error, got %q", req.Model)
	}
}
