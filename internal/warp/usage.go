package warp

import (
	warpapi "github.com/warpdotdev/warp-proto-apis/apis/multi_agent/v1/gen/go"

	"orchids-api/internal/warpproto"
)

var errUsage = warpproto.ErrInvalid

type observedUsage warpproto.Measurement

func extractUsage(finish *warpapi.ResponseEvent_StreamFinished) (observedUsage, error) {
	usage, err := warpproto.Parse(finish)
	return observedUsage(usage), err
}

// streamUsageEvent carries the provider's explicit input-token contract to the
// shared handler. request_charges reports ordinary input separately from cache
// reads and writes; legacy total_input has no such exclusive-input guarantee.
// Keep event() separate: diagnostics must retain the original numeric counts.
func (u observedUsage) streamUsageEvent() map[string]any {
	out := u.event()
	if u.Source == "request_charges" {
		out["inputTokensSemantics"] = "exclusive_cache"
		if u.IncompleteContributors {
			out["inputTokensIncomplete"] = true
		}
	}
	return out
}

// event carries only numeric request-scoped observations, never a credit ceiling.
func (u observedUsage) event() map[string]any {
	out := map[string]any{}
	for key, value := range map[string]*uint64{"inputTokens": u.InputTokens, "outputTokens": u.OutputTokens, "cacheReadTokens": u.CacheReadTokens, "cacheWriteTokens": u.CacheWriteTokens} {
		if value != nil {
			if *value > uint64(^uint(0)>>1) {
				continue
			}
			out[key] = int(*value)
		}
	}
	for key, value := range map[string]*float64{"warpInferenceCredits": u.InferenceCredits, "warpPlatformCredits": u.PlatformCredits, "warpInferenceCents": u.InferenceCents, "warpPlatformCents": u.PlatformCents} {
		if value != nil {
			out[key] = *value
		}
	}
	return out
}
