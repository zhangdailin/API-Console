package warpproto

import warpapi "github.com/warpdotdev/warp-proto-apis/apis/multi_agent/v1/gen/go"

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
