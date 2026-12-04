package chatwire

import (
	"strings"

	"encoding/json"

	"orchids-api/internal/util"
)

func hasRequestField(fields map[string]json.RawMessage, wireName string) bool {
	if _, ok := fields[wireName]; ok {
		return true
	}
	for key := range fields {
		if MatchRequestField(key, wireName) {
			return true
		}
	}
	return false
}

func (r *Request) UnmarshalJSON(data []byte) error {
	type alias Request
	decoded := alias{
		ReasoningReplay: r.ReasoningReplay,
		StartedAt:       r.StartedAt,
		SourceOperation: r.SourceOperation,
	}
	aux := struct {
		*alias
		Stream              any `json:"stream"`
		Temperature         any `json:"temperature,omitempty"`
		TopP                any `json:"top_p,omitempty"`
		MaxTokens           any `json:"max_tokens,omitempty"`
		MaxCompletionTokens any `json:"max_completion_tokens,omitempty"`
		User                any `json:"user,omitempty"`
		SafetyIdentifier    any `json:"safety_identifier,omitempty"`
		ParallelToolCalls   any `json:"parallel_tool_calls,omitempty"`
		Stop                any `json:"stop,omitempty"`
	}{
		alias: &decoded,
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	var rawMap map[string]json.RawMessage
	_ = json.Unmarshal(data, &rawMap)
	streamRaw, streamProvided := rawMap["stream"]
	if streamProvided {
		s := strings.TrimSpace(string(streamRaw))
		if s == "" || strings.EqualFold(s, "null") {
			streamProvided = false
		}
	}
	stream, err := ParseLooseBoolAny(aux.Stream)
	if err != nil {
		return err
	}
	temp, err := ParseLooseFloatAny(aux.Temperature)
	if err != nil {
		return err
	}
	topP, err := ParseLooseFloatAny(aux.TopP)
	if err != nil {
		return err
	}
	maxTokens, err := ParseLooseIntAny(aux.MaxTokens)
	if err != nil {
		return err
	}
	maxCompletionTokens, err := ParseLooseIntAny(aux.MaxCompletionTokens)
	if err != nil {
		return err
	}
	parallelToolCalls, err := ParseLooseBoolAnyForField(aux.ParallelToolCalls, "parallel_tool_calls")
	if err != nil {
		return err
	}
	stop, err := ParseStringList(aux.Stop, "stop")
	if err != nil {
		return err
	}

	decoded.Stream = stream
	decoded.StreamProvided = streamProvided
	decoded.Temperature = temp
	decoded.TopP = topP
	decoded.MaxTokens = nil
	decoded.MaxCompletionTokens = nil
	if hasRequestField(rawMap, "max_tokens") {
		decoded.MaxTokens = &maxTokens
	}
	if hasRequestField(rawMap, "max_completion_tokens") {
		decoded.MaxCompletionTokens = &maxCompletionTokens
		// max_tokens is deprecated in favour of max_completion_tokens, so when a
		// caller sends both the newer field decides the output budget.
		decoded.MaxTokens = &maxCompletionTokens
	}
	decoded.SafetyIdentifier = util.FirstNonEmpty(ParseLooseStringAny(aux.SafetyIdentifier), ParseLooseStringAny(aux.User))
	decoded.ParallelToolCalls = nil
	if _, ok := rawMap["parallel_tool_calls"]; ok {
		decoded.ParallelToolCalls = &parallelToolCalls
	}
	decoded.Stop = stop
	decoded.PromptCacheKey = strings.TrimSpace(decoded.PromptCacheKey)
	*r = Request(decoded)
	return nil
}
