package handler

import (
	"encoding/json"

	"orchids-api/internal/tiktoken"
)

// estimateToolsTokens reports how many tokens the tool definitions contribute.
//
// It measures the tools exactly as they are forwarded. The previous version
// measured a compacted projection of them — an allowlist of at most 24 tools,
// every description cut to 128 characters and every schema to 4 KiB — which
// described a request this gateway never sends. The number is what a client
// budgets against (directly through /v1/messages/count_tokens), so under-
// reporting it let a client believe it had room it did not have.
func estimateToolsTokens(tools []any) int {
	if len(tools) == 0 {
		return 0
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		return 0
	}
	var estimator tiktoken.Estimator
	estimator.AddBytes(raw)
	return estimator.Count()
}
