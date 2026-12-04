package warpproto

import (
	"net/http"
	"net/url"
	"regexp"

	warpapi "github.com/warpdotdev/warp-proto-apis/apis/multi_agent/v1/gen/go"
)

// ClientVersion is the pinned Warp client release string shared by the gateway
// and standalone verification tooling.
const ClientVersion = "v0.2026.08.19.08.15.stable_01"

var modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// ValidModelID reports whether id matches the Warp model identifier grammar.
func ValidModelID(id string) bool {
	return modelIDPattern.MatchString(id)
}

// ValidVerificationURL accepts only official HTTPS Warp verification links
// without user credentials, custom ports, or fragments.
func ValidVerificationURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" &&
		(u.Hostname() == "app.warp.dev" || u.Hostname() == "warp.dev") && u.Fragment == ""
}

// ApplyClientHeaders sets the common Warp HTTP client headers.
func ApplyClientHeaders(header http.Header, contentType, token string) {
	header.Set("Content-Type", contentType)
	header.Set("Accept", "application/json")
	header.Set("X-Warp-Client-ID", "warp-app")
	header.Set("X-Warp-OS-Category", "Linux")
	header.Set("X-Warp-OS-Name", "Linux")
	header.Set("User-Agent", "")
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
}

// GraphQLRequestContext returns the standard Warp GraphQL requestContext object.
func GraphQLRequestContext() map[string]any {
	return map[string]any{
		"clientContext": map[string]any{"version": ClientVersion},
		"osContext":     map[string]any{"category": "Linux", "name": "Linux", "version": "", "linuxKernelVersion": nil},
	}
}

// TextSettings disables platform execution and keeps a nonempty passive tool fence.
func TextSettings(model string) *warpapi.Request_Settings {
	no := false
	autonomy, isolation := warpapi.AutonomyLevel_SUPERVISED, warpapi.IsolationLevel_SANDBOX
	return warpapi.Request_Settings_builder{
		ModelConfig:                 warpapi.Request_Settings_ModelConfig_builder{Base: &model}.Build(),
		RulesEnabled:                &no,
		WebContextRetrievalEnabled:  &no,
		SupportsParallelToolCalls:   &no,
		UseAnthropicTextEditorTools: &no,
		PlanningEnabled:             &no,
		WarpDriveContextEnabled:     &no,
		SupportsCreateFiles:         &no,
		// An empty list permits ANY tool. This passive fence advertises no
		// executable tool; suggestions are also disabled explicitly below.
		SupportedTools:                             []warpapi.ToolType{warpapi.ToolType_SUGGEST_PROMPT},
		SupportedCliAgentTools:                     []warpapi.ToolType{warpapi.ToolType_SUGGEST_PROMPT},
		SupportsLongRunningCommands:                &no,
		ShouldPreserveFileContentInHistory:         &no,
		SupportsTodosUi:                            &no,
		SupportsLinkedCodeBlocks:                   &no,
		SupportsStartedChildTaskMessage:            &no,
		SupportsSuggestPrompt:                      &no,
		SupportsReadImageFiles:                     &no,
		SupportsReasoningMessage:                   &no,
		AutonomyLevel:                              &autonomy,
		IsolationLevel:                             &isolation,
		WebSearchEnabled:                           &no,
		SupportsV4AFileDiffs:                       &no,
		SupportsSummarizationViaMessageReplacement: &no,
		SupportsBundledSkills:                      &no,
		SupportsResearchAgent:                      &no,
		SupportsOrchestrationV2:                    &no,
		SupportsBackgroundComputerUse:              &no,
		SupportsOrchestrationRunners:               &no,
		SupportsCreateFileOverwrite:                &no,
		SupportsStoredScreenshots:                  &no,
		SupportsChatgptSubscriptionError:           &no,
		SupportsServerSideAgentMessageInjection:    &no,
		SupportsChatgptSubscriptionCopyText:        &no,
	}.Build()
}

// InputContext uses synthetic environment fields and carries optional inline images.
func InputContext(images []*warpapi.InputContext_Image) *warpapi.InputContext {
	no := false
	empty := ""
	platform, shell := "Linux", "sh"
	return warpapi.InputContext_builder{
		Directory:       warpapi.InputContext_Directory_builder{Pwd: &empty, Home: &empty, PwdFileSymbolsIndexed: &no}.Build(),
		OperatingSystem: warpapi.InputContext_OperatingSystem_builder{Platform: &platform, Distribution: &empty}.Build(),
		Shell:           warpapi.InputContext_Shell_builder{Name: &shell, Version: &empty}.Build(),
		Images:          images,
	}.Build()
}

// PrimaryText constructs a single plain user query for the primary agent.
func PrimaryText(query string) *warpapi.Request_Input_UserInputs_UserInput {
	agent := warpapi.AgentType_AGENT_TYPE_PRIMARY
	return warpapi.Request_Input_UserInputs_UserInput_builder{
		UserQuery: warpapi.Request_Input_UserQuery_builder{Query: &query, Mode: warpapi.UserQueryMode_builder{}.Build(), IntendedAgent: &agent}.Build(),
	}.Build()
}
