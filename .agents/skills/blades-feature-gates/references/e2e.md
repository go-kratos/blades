# Check an endpoint with the Blades E2E tests

## Check the request format offline

Run from the repository root. `tests/e2e` has its own Go module.

```sh
(cd tests/e2e && go test -race -count=1 -v -run '^TestFullStackWire' .)
```

The [wire regression tests](../../../../tests/e2e/wire_regression_test.go) use local HTTP servers with scripted responses. They show what Blades sends. A real gateway can still strip a field or accept it without making the tool callable.

| Case | Evidence |
| --- | --- |
| `TestFullStackWireOpenAIChatActivatorAndInlineTools` | Stable tool list, prompt prefix and cache key, plus `<tools_added>` in the activation result |
| `TestFullStackWireOpenAIResponsesAnchoringModes` | Stable baseline and cache key across `additional_tools`, `tool_search` and `tools_added` subtests |
| `TestFullStackWireAnthropicActivatorInlineToolsAndPromptCache` | Stable tool list and the beta header for `tool_addition`, with a separate text-only `tools_added` case |
| `TestFullStackWirePromptOnlyPluginActivatorAcrossProtocols` | Prompt-only and mixed batch activations keep `"tools":[]` instructions in the tool result without extra anchors or duplication across Chat, Responses and Messages |

For cache breakpoint assertions and fallback behavior, see the [Anthropic](../../../../contrib/anthropic/inline_tools_test.go) and [OpenAI](../../../../contrib/openai/inline_tools_test.go) adapter tests.

## Compare a live endpoint with top-level tools

Use the [live harness](../../../../tests/e2e/live_llm_test.go) only for authorized model calls. They may incur charges. Export `BLADES_E2E_PROVIDER` (`openai-chat`, `openai-responses`, or `anthropic`), `BLADES_E2E_BASE_URL` and `BLADES_E2E_MODEL` for the intended endpoint. Supply credentials through the environment. `BLADES_E2E_API_KEY` takes precedence over the selected provider's `OPENAI_API_KEY` or `ANTHROPIC_API_KEY`.

This example uses OpenAI Responses. From the repository root, run the baseline first. Once it passes, repeat with the candidate mode. Keep the model, gateway, and other gates fixed.

```sh
cd tests/e2e
BLADES_E2E_PROVIDER=openai-responses \
BLADES_E2E_FEATURES='PromptCache=false,InlineTools=false,ToolNamespace=true' \
BLADES_E2E_TOOL_ANCHORING=off \
go test -count=1 -v -run '^TestLiveLLM_ActivatorOnDemandPluginDiscovery$' .

BLADES_E2E_PROVIDER=openai-responses \
BLADES_E2E_FEATURES='PromptCache=false,InlineTools=true,ToolNamespace=true' \
BLADES_E2E_TOOL_ANCHORING=additional_tools \
go test -count=1 -v -run '^TestLiveLLM_ActivatorOnDemandPluginDiscovery$' .
```

- **Responses** also accepts `tools_added` and `tool_search` in the harness. Change `BLADES_E2E_PROVIDER` in both commands for other protocols. For `anthropic`, compare `off` with `tool_addition` or `tools_added`. For `openai-chat`, only `InlineTools` controls text disclosure.
- To test provider defaults, unset both `BLADES_E2E_TOOL_ANCHORING` and its fallback `BLADES_E2E_RESPONSES_ANCHORING`. An explicit mode can mask a gate change.
- Check that the named test ran and passed. A missing key yields `SKIP`. The discovery case requires weather and inventory tool calls, zero billing calls, and a reply containing `SUNNY-21` and `318`. A successful HTTP response alone cannot establish this.
- The discovery case forces `ToolNamespace=true` after parsing the environment. `TestLiveLLM_MultiPluginToolNamespaceAndContextInjector` checks two plugins with the same tool name. `TestLiveLLM_ActivatorLazyResolverAndScopedPolicy` respects the supplied gates and exercises resolver discovery. `TestLiveLLM_SkillsAndActivatorComposition` checks skill and plugin composition. `TestLiveLLM_ActivatorPromptOnlyPlugin` checks prompt-only and mixed prompt-plus-tool activations.

The live assertions cover behavior. For cache performance, measure `model.Usage.InputCachedTokens` and latency separately across comparable requests with a sufficiently long shared prefix. Keep credentials and private request bodies out of the [provider matrix](../../../../contrib/providers/doc.go).
