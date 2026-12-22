// Package providers documents empirically verified Blades provider, feature-gate,
// and inline tool-anchoring configurations for production LLM backends when using
// dynamic tool disclosure (skills, plugin/activator, or tools.DynamicResolver).
//
// # Configuration Principles
//
// Optimal settings depend on two runtime properties of the target model endpoint:
//
//  1. Decoder constraint mode: whether the inference engine allows emitting tool
//     calls from plain-text <tools_added> declarations in tool outputs, or
//     strictly constrains tool_calls token sampling (via FSM / logit masking) to
//     functions registered in protocol-level tool fields.
//  2. Gateway wire pass-through: whether the serving endpoint or proxy natively
//     parses vendor-specific inline tool blocks (Responses additional_tools or
//     tool_search_output; Anthropic inline-tools-2026-09-15 tool_addition), or
//     only forwards standard tool-result text.
//
// The agent and provider evaluate gates independently. The examples pass the
// same map to both. On the agent, PromptCache adds a session ID as CacheHint.Key,
// ToolNamespace qualifies plugin tool names, and InlineTools lets an activator
// using WithAnchorInstructions(true) omit instructions from activation results
// for targets that disclose tools. Prompt-only targets keep their instructions.
// On the provider, PromptCache enables cache mapping and InlineTools selects the
// default inline format. An explicit anchoring mode overrides the provider gate.
// Leave WithAnchorInstructions off when the endpoint may ignore inline anchors.
//
// Quick-reference matrix for verified models:
//
//	Model                  | Decoder Mode        | Primary Provider      | InlineTools | Anchoring Mode
//	-----------------------|---------------------|-----------------------|-------------|------------------------------
//	deepseek-v4.1-flash    | Unconstrained       | openai.NewChat        | true        | tools_added
//	qwen3.8-flash          | Unconstrained       | openai.NewChat        | true        | tools_added
//	step-5-preview         | Unconstrained       | openai.NewChat        | true        | tools_added
//	hy4                    | Unconstrained       | openai.NewChat        | true        | tools_added
//	hy4-flash              | Unconstrained       | openai.NewChat        | true        | tools_added
//	kimi-k3.1-pro / k3.1   | Grammar-constrained | openai.NewResponses   | true        | additional_tools
//	MiniMax-M4             | Grammar-constrained | openai.NewResponses   | true        | additional_tools
//	glm-5.4                | Grammar-constrained | openai.NewResponses   | false       | (top-level tools)
//	mimo-v2.6-flash        | Attention-sensitive | openai.NewChat        | false       | (top-level tools)
//	mimo-v2.6-pro          | Alignment-guarded   | anthropic.NewModel    | false       | (top-level tools)
//
// # DeepSeek (deepseek-v4.1-flash)
//
// Runtime traits:
//   - Unconstrained tool-name decoding: reads <tools_added> JSON schemas embedded
//     in tool result text and invokes newly disclosed tools directly without
//     mutating top-level tools[].
//   - Compatibility gateways in front of DeepSeek typically strip vendor-specific
//     additional_tools / tool_addition blocks and reject tool_search_call, while
//     forwarding standard tool output text verbatim.
//   - Multi-step tool reasoning: openai.NewChat automatically extracts and replays
//     reasoning_content across assistant tool-call turns.
//
// Recommended primary setup — OpenAI Chat Completions (/v1/chat/completions):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		model.FeatureInlineTools:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	provider := openai.NewChat(
//		"deepseek-v4.1-flash",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(gates),
//	)
//	agent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(provider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Alternative protocols (/v1/responses and /v1/messages):
//
// When routing deepseek-v4.1-flash through Responses or Anthropic Messages
// gateways, select the tools_added anchoring mode so incremental tool schemas
// stay inside function_call_output / tool_result text while baseline tools[] and
// cache prefixes remain byte-identical across turns:
//
//	// OpenAI Responses (/v1/responses)
//	respProvider := openai.NewResponses(
//		"deepseek-v4.1-flash",
//		openai.WithResponsesBaseURL(baseURL),
//		openai.WithResponsesAPIKey(apiKey),
//		openai.WithResponsesFeatures(gates),
//		openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringToolsAdded),
//	)
//
//	// Anthropic Messages (/v1/messages)
//	anthProvider := anthropic.NewModel(
//		"deepseek-v4.1-flash",
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(gates),
//		anthropic.WithToolAnchoring(anthropic.ToolAnchoringToolsAdded),
//	)
//
// # Moonshot Kimi (k3.1-pro / kimi-k3.1-pro)
//
// Runtime traits:
//   - Grammar-constrained tool-call decoding: the inference server masks
//     tool_calls sampling strictly to functions registered in protocol tool
//     schemas. Plain-text <tools_added> (tools_added mode) cannot unlock new
//     callable tool names on Kimi endpoints across any protocol.
//   - Mutating top-level tools[] invalidates Kimi's KV prefix cache and triggers
//     a full prefix cache rewrite on the turn where tools change.
//   - Moonshot's /v1/responses endpoint natively supports developer
//     additional_tools items, registering newly disclosed tools into the
//     constrained decoder without mutating top-level tools[] (whereas
//     tool_search_call and Anthropic tool_addition return HTTP 400).
//
// Recommended primary setup — OpenAI Responses (/v1/responses with additional_tools):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		model.FeatureInlineTools:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	provider := openai.NewResponses(
//		"kimi-k3.1-pro", // or "k3.1-pro" depending on endpoint model ID
//		openai.WithResponsesBaseURL(baseURL),
//		openai.WithResponsesAPIKey(apiKey),
//		openai.WithResponsesFeatures(gates),
//		openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringAdditionalTools),
//	)
//	agent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(provider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Fallback protocols (/v1/chat/completions and /v1/messages):
//
// When using Chat Completions or Anthropic Messages with Kimi, keep
// model.FeatureInlineTools disabled (false) so newly activated tools expand
// top-level tools[] into the constrained decoder, while keeping
// model.FeaturePromptCache enabled for steady-state prefix caching and
// reasoning_content / thinking replay:
//
//	fallbackGates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	chatProvider := openai.NewChat(
//		"kimi-k3.1-pro",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(fallbackGates),
//	)
//
//	anthProvider := anthropic.NewModel(
//		"kimi-k3.1-pro",
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(fallbackGates),
//	)
//
// # MiniMax (MiniMax-M4)
//
// Runtime traits:
//   - Grammar-constrained tool-call decoding: like Kimi, MiniMax-M4 restricts
//     tool_calls emission to protocol-registered tool schemas and refuses
//     plain-text <tools_added> declarations.
//   - Native /v1/responses additional_tools support: MiniMax's Responses endpoint
//     natively parses developer additional_tools items into the active tool
//     grammar while keeping top-level tools[] unchanged, avoiding Turn-2 prefix
//     cache misses and achieving >90% incremental KV cache hit rates across
//     multi-step tool activations (whereas tool_search_call and Anthropic
//     tool_addition return HTTP 400).
//
// Recommended primary setup — OpenAI Responses (/v1/responses with additional_tools):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		model.FeatureInlineTools:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	provider := openai.NewResponses(
//		"MiniMax-M4",
//		openai.WithResponsesBaseURL(baseURL),
//		openai.WithResponsesAPIKey(apiKey),
//		openai.WithResponsesFeatures(gates),
//		openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringAdditionalTools),
//	)
//	agent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(provider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Fallback protocols (/v1/chat/completions and /v1/messages):
//
// Disable model.FeatureInlineTools (keep default false) so newly unlocked tools
// expand top-level tools[], and enable model.FeaturePromptCache alongside
// plugin.FeatureToolNamespace. On /v1/messages, anthropic.NewModel automatically
// preserves MiniMax-M4's signed thinking blocks across tool turns:
//
//	fallbackGates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	chatProvider := openai.NewChat(
//		"MiniMax-M4",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(fallbackGates),
//	)
//
//	anthProvider := anthropic.NewModel(
//		"MiniMax-M4",
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(fallbackGates),
//	)
//
// # Zhipu GLM (glm-5.4)
//
// Runtime traits:
//   - Grammar-constrained tool-call decoding: glm-5.4 constrains tool_calls
//     generation strictly to top-level tools[]; plain-text <tools_added> is
//     masked back to baseline tools by the server sampler and cannot register
//     new callable tool tokens.
//   - No inline tool wire extension: serving gateways for glm-5.4 strip
//     Responses additional_tools / tool_search items and Anthropic tool_addition
//     blocks. Keep model.FeatureInlineTools disabled (false) across all
//     protocols so dynamic tools expand top-level tools[] directly.
//   - Sticky cache routing: /v1/responses honors prompt_cache_key for steady-state
//     KV prefix hits (>90% hit rate once tools[] stabilizes) and delivers the
//     lowest multi-turn latency, whereas /v1/chat/completions endpoints without
//     sticky routing may miss replica-local KV caches. /v1/messages preserves
//     signed thinking blocks and ephemeral cache_control breakpoints cleanly.
//
// Recommended primary setup — OpenAI Responses (/v1/responses with top-level tools):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	provider := openai.NewResponses(
//		"glm-5.4",
//		openai.WithResponsesBaseURL(baseURL),
//		openai.WithResponsesAPIKey(apiKey),
//		openai.WithResponsesFeatures(gates),
//	)
//	agent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(provider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Alternative setups (/v1/chat/completions and /v1/messages):
//
//	// OpenAI Chat Completions (/v1/chat/completions)
//	chatProvider := openai.NewChat(
//		"glm-5.4",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(gates),
//	)
//
//	// Anthropic Messages (/v1/messages)
//	anthProvider := anthropic.NewModel(
//		"glm-5.4",
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(gates),
//	)
//
// # Alibaba Qwen (qwen3.8-flash)
//
// Runtime traits:
//   - Dual inline-tool compatibility: qwen3.8-flash features unconstrained
//     tool-call decoding (invoking plain-text <tools_added> schemas directly on
//     Chat, Responses, and Anthropic Messages) AND native DashScope /v1/responses
//     support for developer additional_tools items (whereas tool_search_call is
//     ignored and Anthropic tool_addition returns HTTP 400).
//   - Cache threshold & granularity: DashScope enforces a 1,024-token minimum
//     prefix threshold for KV caching. Above 1,024 tokens, /v1/chat/completions
//     and /v1/responses provide automatic 1,024-token-aligned implicit prefix
//     hits with the lowest latency, while /v1/messages honors explicit
//     ephemeral_5m cache_control breakpoints at exact token granularity.
//
// Recommended primary setup — OpenAI Chat Completions (/v1/chat/completions, lowest latency):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		model.FeatureInlineTools:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	provider := openai.NewChat(
//		"qwen3.8-flash",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(gates),
//	)
//	agent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(provider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Alternative setups (/v1/responses and /v1/messages, both with InlineTools=true):
//
//	// OpenAI Responses (/v1/responses — supports default additional_tools and tools_added)
//	respProvider := openai.NewResponses(
//		"qwen3.8-flash",
//		openai.WithResponsesBaseURL(baseURL),
//		openai.WithResponsesAPIKey(apiKey),
//		openai.WithResponsesFeatures(gates),
//	)
//
//	// Anthropic Messages (/v1/messages — fine-grained ephemeral_5m cache_control + tools_added)
//	anthProvider := anthropic.NewModel(
//		"qwen3.8-flash",
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(gates),
//		anthropic.WithToolAnchoring(anthropic.ToolAnchoringToolsAdded),
//	)
//
// # StepFun (step-5-preview)
//
// Runtime traits:
//   - Unconstrained tool-name decoding: reliably invokes newly disclosed tools
//     declared via <tools_added> inside tool results without mutating top-level
//     tools[].
//   - Gateway pass-through: serving gateways strip Responses additional_tools
//     and Anthropic tool_addition blocks and reject tool_search_call with HTTP
//     400, while preserving standard tool output text across all protocols.
//   - KV prefix caching: achieves ~58%–62% cumulative cache hit rates (up to
//     ~92% peak turn hits on 256-token-aligned prefixes) with zero Turn-2 cache
//     invalidation when InlineTools is enabled.
//
// Recommended primary setup — OpenAI Chat Completions (/v1/chat/completions):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		model.FeatureInlineTools:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	provider := openai.NewChat(
//		"step-5-preview",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(gates),
//	)
//	agent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(provider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Alternative setups (/v1/responses and /v1/messages, explicitly using tools_added):
//
//	respProvider := openai.NewResponses(
//		"step-5-preview",
//		openai.WithResponsesBaseURL(baseURL),
//		openai.WithResponsesAPIKey(apiKey),
//		openai.WithResponsesFeatures(gates),
//		openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringToolsAdded),
//	)
//
//	anthProvider := anthropic.NewModel(
//		"step-5-preview",
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(gates),
//		anthropic.WithToolAnchoring(anthropic.ToolAnchoringToolsAdded),
//	)
//
// # Tencent Hunyuan (hy4 / hy4-flash)
//
// Runtime traits:
//   - Unconstrained tool-name decoding: both hy4 and hy4-flash read <tools_added>
//     JSON schemas from tool outputs and invoke newly disclosed tools directly.
//   - Responses protocol caveat: Hunyuan /v1/responses gateways reject the
//     default additional_tools item with HTTP 400 (and return empty output on
//     tool_search_call), so callers using openai.NewResponses with InlineTools
//     enabled MUST configure openai.ResponsesToolAnchoringToolsAdded explicitly.
//     Similarly, Anthropic tool_addition blocks are stripped on /v1/messages, so
//     configure anthropic.ToolAnchoringToolsAdded there as well.
//   - KV prefix caching: 64-token-aligned prefix caching delivers ~62%–64%
//     cumulative hit rates (>94% peak turn hits) on hy4-flash and ~53%–57%
//     cumulative hit rates (~90% peak turn hits) on hy4, with openai.NewChat
//     providing the lowest multi-turn latency on hy4.
//
// Recommended primary setup — OpenAI Chat Completions (/v1/chat/completions):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		model.FeatureInlineTools:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	provider := openai.NewChat(
//		"hy4", // or "hy4-flash"
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(gates),
//	)
//	agent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(provider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Alternative setups (/v1/responses and /v1/messages, requiring tools_added):
//
//	respProvider := openai.NewResponses(
//		"hy4", // or "hy4-flash"
//		openai.WithResponsesBaseURL(baseURL),
//		openai.WithResponsesAPIKey(apiKey),
//		openai.WithResponsesFeatures(gates),
//		openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringToolsAdded),
//	)
//
//	anthProvider := anthropic.NewModel(
//		"hy4", // or "hy4-flash"
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(gates),
//		anthropic.WithToolAnchoring(anthropic.ToolAnchoringToolsAdded),
//	)
//
// # Xiaomi MiMo (mimo-v2.6-flash / mimo-v2.6-pro)
//
// Runtime traits:
//   - Top-level tools[] required for reliability: mimo-v2.6-pro is explicitly
//     aligned to refuse <tools_added> schemas inside tool outputs as
//     unregistered functions, while mimo-v2.6-flash can lose attention over
//     <tools_added> tools after extended safety reasoning (>2.5k chars) and fall
//     back to repeating baseline tools. Serving gateways also reject Responses
//     additional_tools / tool_search with HTTP 400 and strip Anthropic
//     tool_addition. Keep model.FeatureInlineTools disabled (false) on both
//     variants so newly activated tools expand top-level tools[].
//   - Cache & protocol selection:
//   - On mimo-v2.6-flash, KV caching activates above ~1,024 prefix tokens
//     (>92% peak turn hits), and openai.NewChat delivers the lowest latency
//     (significantly faster than /v1/responses).
//   - On mimo-v2.6-pro, KV caching activates from 256–384 tokens (~44%–47%
//     cumulative hit rate, >91%–94% peak turn hits), with anthropic.NewModel
//     and openai.NewChat offering the best throughput and cache hit rates.
//
// Recommended setup for mimo-v2.6-flash — OpenAI Chat Completions (/v1/chat/completions):
//
//	gates := map[string]bool{
//		model.FeaturePromptCache:    true,
//		plugin.FeatureToolNamespace: true,
//	}
//	flashProvider := openai.NewChat(
//		"mimo-v2.6-flash",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(gates),
//	)
//	flashAgent, err := blades.NewAgent(
//		"assistant",
//		blades.WithModel(flashProvider),
//		blades.WithFeatures(gates),
//		blades.WithPlugins(plugins...),
//	)
//
// Recommended setup for mimo-v2.6-pro — Anthropic Messages (/v1/messages) or OpenAI Chat:
//
//	proProvider := anthropic.NewModel(
//		"mimo-v2.6-pro",
//		anthropic.WithBaseURL(anthBaseURL),
//		anthropic.WithAPIKey(apiKey),
//		anthropic.WithFeatures(gates),
//	)
//
//	// Or via OpenAI Chat Completions (/v1/chat/completions)
//	proChatProvider := openai.NewChat(
//		"mimo-v2.6-pro",
//		openai.WithBaseURL(baseURL),
//		openai.WithAPIKey(apiKey),
//		openai.WithChatFeatures(gates),
//	)
package providers
