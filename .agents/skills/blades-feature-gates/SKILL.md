---
name: blades-feature-gates
description: Choose, configure, and verify Blades feature gates for a model, gateway, or Go provider adapter. Use for PromptCache, InlineTools, ToolNamespace, tool anchoring modes, or diagnosing why a model cannot call newly disclosed tools.
---

# Blades feature gates

Identify the model ID, gateway, and API protocol. Check the matching section of the [provider matrix](../../../contrib/providers/doc.go), including its fallback protocols. For example, the documented Kimi K3.1 and MiniMax-M4 endpoints use `additional_tools` on Responses and top-level tools on Chat and Messages.

## Choose the gates

All three gates default to off. The [agent](../../../option.go) and each provider evaluate gates independently. Pass the same map to both unless their settings intentionally differ. [Unregistered names](../../../model/feature.go) are ignored, including typos.

| Gate | When to enable | Effect |
| --- | --- | --- |
| `plugin.FeatureToolNamespace` | Plugin tools share names or need stable qualification | The agent qualifies names such as `github____search` and resolves calls back to the plugin. Providers use the advertised names. |
| `model.FeaturePromptCache` | The endpoint supports cache hints and requests share a prefix | The agent copies a nonempty session ID into `model.CacheHint.Key`. OpenAI maps a key to `prompt_cache_key`. Anthropic uses ephemeral `cache_control` breakpoints. |
| `model.FeatureInlineTools` | The endpoint reliably calls tools declared after activation and preserving the original tool list matters | The provider moves valid anchored schemas out of top-level `tools[]`. With the agent gate enabled, `activator.WithAnchorInstructions(true)` omits instructions from the result only for targets that disclose tools. |

Dynamic tools work with inline disclosure off. Leave `WithAnchorInstructions` off if the endpoint may ignore anchors or the provider may fall back to top-level tools. This keeps instructions in the activation result.

## Configure both sides

| Protocol | Provider option | Default with `InlineTools=true` | Explicit modes |
| --- | --- | --- | --- |
| [OpenAI Chat](../../../contrib/openai/chat.go) | `openai.WithChatFeatures(gates)` | `<tools_added>` in tool text | Gate only |
| [OpenAI Responses](../../../contrib/openai/responses.go) | `openai.WithResponsesFeatures(gates)` | `additional_tools` | `openai.WithResponsesToolAnchoring` supports `additional_tools`, `tool_search`, `tools_added`, `off` |
| [Anthropic Messages](../../../contrib/anthropic/claude.go) | `anthropic.WithFeatures(gates)` | `tool_addition` with the beta header | `anthropic.WithToolAnchoring` supports `tool_addition`, `tools_added`, `off` |

A recognized explicit mode overrides the provider gate in either direction. The [Gemini adapter](../../../contrib/gemini/gemini.go) currently sends top-level tools and exposes no feature option.

To inline tools on the documented `hy4` Responses gateway, select `tools_added` explicitly. This gateway rejects the default `additional_tools` format.

```go
package example

import (
	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/contrib/openai"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
)

func newAssistant(baseURL, apiKey string, plugins ...plugin.Plugin) (blades.Agent, error) {
	gates := map[string]bool{
		model.FeaturePromptCache:    true,
		model.FeatureInlineTools:    true,
		plugin.FeatureToolNamespace: true,
	}
	provider := openai.NewResponses("hy4",
		openai.WithResponsesBaseURL(baseURL),
		openai.WithResponsesAPIKey(apiKey),
		openai.WithResponsesFeatures(gates),
		openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringToolsAdded),
	)
	return blades.NewAgent("assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithPlugins(plugins...),
	)
}
```

For text configuration, use `model.ParseFeatureGates("PromptCache=true,InlineTools=false,ToolNamespace=true")` and handle its error. To restore top-level tools, also remove any explicit inline mode or select `off`.

## Decide for a new model or gateway

1. Establish a working baseline with `InlineTools=false` and all tools at the top level. Verify that the model activates a plugin and calls the requested tool on a later turn.
2. Determine which declarations the gateway preserves and the decoder accepts. If the model can call names introduced in tool-result text, try `tools_added`. If decoding requires protocol registration, test a supported native mode such as Responses `additional_tools` or Messages `tool_addition`. Test Responses `tool_search` separately.
3. Compare with the baseline using [the E2E procedure](references/e2e.md) and `TestLiveLLM_ActivatorOnDemandPluginDiscovery`. Keep top-level tools if the gateway rejects or strips declarations, the model repeats activation, or tool calls become unreliable. The matrix recommends this fallback for `glm-5.4` and both MiMo v2.6 variants.
4. Evaluate caching separately with repeated, representative prefixes. Check reported cached tokens and latency. Record the tested model, gateway, protocol, gate values, mode, and evidence when updating the matrix. Label untested settings as provisional.

## Add support in a provider adapter

Reuse an existing adapter when the endpoint speaks a supported protocol. For a new protocol, expose a `WithFeatures` option in `contrib/<provider>` and call `model.NewFeatures(gates, specs...)` once per provider instance. Register `model.PromptCacheFeatureSpec` and `model.InlineToolsFeatureSpec` only for features the adapter implements. Leave namespacing to the agent.

Merge request options over defaults with `model.MergeOptions`. Map cache hints only when supported. For inline encoding, call [model.ResolveToolAnchors](../../../model/tool_anchor.go) on a request copy with the merged options. A paired tool call and result identify where each batch belongs. Unmatched tools stay at the top level. If the baseline would be empty, all tools stay there.

Cover disabled gates, explicit overrides, cache fields, and missing anchors after compaction in provider tests. Extend [the wire tests](../../../tests/e2e/wire_regression_test.go) for new encodings and [the live harness](../../../tests/e2e/live_llm_test.go) when adding a protocol.
