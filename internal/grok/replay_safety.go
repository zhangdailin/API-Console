package grok

import (
	"strings"

	"orchids-api/internal/chatwire"
	"orchids-api/internal/responses"
	"orchids-api/internal/util"
)

// requestReplayUnsafe reports whether replaying this request on another
// account could duplicate an external side effect: a hosted tool may already
// have run, so a failure is not retried elsewhere.
func requestReplayUnsafe(req *chatwire.Request) bool {
	if req == nil {
		return false
	}
	if req.WebSearchOptions != nil || len(req.MCPServers) > 0 {
		return true
	}
	if unsafeDeclarations(req.ResponsesTools, 0) {
		return true
	}
	for _, tool := range req.Tools {
		declaration := tool.Raw
		if declaration == nil {
			declaration = map[string]any{"type": tool.Type}
		}
		switch strings.ToLower(strings.TrimSpace(util.FirstNonEmpty(tool.Type, chatwire.ParseLooseStringAny(declaration["type"])))) {
		case "", "function", "custom", "local_shell", "apply_patch", "tool_search":
			continue
		case "shell":
			environment, _ := declaration["environment"].(map[string]any)
			if strings.ToLower(strings.TrimSpace(chatwire.ParseLooseStringAny(environment["type"]))) != "local" {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// Inspect the actual Build declarations, including tools loaded mid-turn.
// Never interpret arbitrary schema fields named "tools" as declarations.
func qualityUnsafePayload(payload map[string]any) bool {
	if payload["web_search_options"] != nil || chatwire.ParseLooseStringAny(payload["previous_response_id"]) != "" {
		return true
	}
	if servers := payload["mcp_servers"]; servers != nil {
		switch v := servers.(type) {
		case []any:
			if len(v) > 0 {
				return true
			}
		case []map[string]any:
			if len(v) > 0 {
				return true
			}
		default:
			return true
		}
	}
	if unsafeDeclarations(responses.InterfaceMaps(payload["tools"]), 0) {
		return true
	}
	for _, item := range responses.InterfaceMaps(payload["input"]) {
		switch item["type"] {
		case "tool_search_output":
			// Server search history is dropped by LowerCodexExtensionTools.
			// Client search output becomes active declarations and must be checked.
			execution, _ := item["execution"].(string)
			if !strings.EqualFold(strings.TrimSpace(execution), "client") {
				continue
			}
			fallthrough
		case "additional_tools":
			if unsafeDeclarations(responses.InterfaceMaps(item["tools"]), 0) {
				return true
			}
		}
	}
	return false
}

func unsafeDeclarations(tools []map[string]any, depth int) bool {
	if depth > 16 {
		return true
	}
	for _, tool := range tools {
		switch strings.ToLower(strings.TrimSpace(chatwire.ParseLooseStringAny(tool["type"]))) {
		case "", "function", "custom", "local_shell", "apply_patch", "tool_search":
			continue
		case "shell":
			env, _ := tool["environment"].(map[string]any)
			if !strings.EqualFold(strings.TrimSpace(chatwire.ParseLooseStringAny(env["type"])), "local") {
				return true
			}
		case "namespace":
			nested := responses.InterfaceMaps(tool["tools"])
			if len(nested) == 0 || unsafeDeclarations(nested, depth+1) {
				return true
			}
		default:
			return true
		}
	}
	return false
}
