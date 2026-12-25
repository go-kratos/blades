---
name: blades-plugin
description: Use when choosing between a Blades Go plugin, a standalone tool, or a skill, writing or reviewing a plugin registered with blades.WithPlugins, or implementing and debugging lazy tool discovery with plugin/activator and activate_plugins.
---

# Blades plugins

## Choose the extension point

| Need | Use |
| --- | --- |
| One always-available tool or a shared tool source | `blades.WithTools` or `blades.WithToolsResolver` |
| One agent-wide lifecycle callback or permission rule | `blades.WithHooks` or `blades.WithPolicy` |
| Outgoing model request rewriting, media inlining, or provider wrapping | `model.Chain` with `model.Middleware` or `model.TransformRequestFunc` |
| Reusable instructions and reference files | `blades.WithSkills` |
| Tools that belong together with instructions, hooks, policy, or per-run state | A named plugin registered with `blades.WithPlugins` |
| Specialized instructions or tools worth an extra model turn | Wrap the plugin in `activator.NewPlugin`. Add a resolver to defer tool discovery. |

## Write and register a plugin

Start with [plugin.New](../../../plugin/builder.go). Give the plugin a stable ID, a description that helps the model choose it, and instructions for using it. Keep provider dependencies in the appropriate `contrib/` module.

This example takes a `tools.Tool` named `calculate`. Pass `false` for immediate access or `true` for on-demand access. Register the capability once, through the chosen path.

```go
package example

import (
	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/go-kratos/blades/tools"
)

func newAssistant(provider model.Provider, calculate tools.Tool, onDemand bool) (blades.Agent, error) {
	math := plugin.New("math",
		plugin.WithDisplayName("Calculator"),
		plugin.WithDescription("Evaluate arithmetic expressions."),
		plugin.WithInstruction("Show the expression and its result."),
		plugin.WithTools(calculate),
	)
	if onDemand {
		math = activator.NewPlugin([]plugin.Plugin{math})
	}
	return blades.NewAgent("assistant", blades.WithModel(provider), blades.WithPlugins(math))
}
```

- Implement `Spec() tools.ToolSpec` for the tool name, description, and input schema. Validate input in `Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error)` and pass `ctx` to downstream calls.
- Add `plugin.WithPolicy` or `plugin.WithHook` for behavior that travels with the plugin. Enforce authorization independently of activation.
- For mutable run state, implement [plugin.Runner](../../../plugin/plugin.go) on a type with `Name() string` or an embedded `plugin.Base`. Have `NewRun` return a fresh plugin for each run.
- For custom tool filtering, use `plugin.WithTurnPlannerFunc`. Preserve the incoming tools and resolver unless deliberately changing them. Register plugins that require their own turn planner or context injector directly. The activator runs its own planning and catalog injection.

## Load instructions and tools on demand

Give each target a unique ID ignoring case, plus nonblank instructions, a tool, or a resolver. For a prompt-only plugin, use `plugin.WithInstruction` or `plugin.WithPrompt`. Its instructions appear in the activation result with `"tools": []`, even with inline tools enabled. A description alone only supplies catalog text.

Keep tool names distinct across targets by default. If names overlap, enable `plugin.FeatureToolNamespace` with `blades.WithFeatures` and use the tool names advertised in the request. The plugin ID stays the same.

1. The first user message includes an `<available_plugins>` catalog. The model sees `activate_plugins` and any always-available tools.
2. The model calls `activate_plugins` with arguments such as `{"identifiers":["math"],"reason":"Evaluate 6 * 7"}`. The successful result lists the discovered tools and, by default, the target instructions.
3. Call `calculate` on the **next model turn**. Calls in the same response as activation cannot use newly activated tools.
4. Blades reconstructs activation from successful tool results in history. If compaction drops that evidence, activate again when needed.

### Defer expensive discovery

The static example constructs the calculator up front and delays exposing its schema. To defer remote discovery too, replace `plugin.WithTools(calculate)` with `plugin.WithResolver(source)` on the target and keep the activator wrapper.

- Keep construction, validation, `Resolver()`, and `NewRun` cheap. They can run before activation, as can target hooks and policies.
- Implement [tools.Resolver](../../../tools/resolver.go). Connect and list tools in `List(ctx)`. The activator uses `ListTurn(ctx)` instead for a `tools.DynamicResolver`. Expect discovery during activation and again while planning later turns. Honor cancellation and reuse connections where appropriate.
- In `Resolve(ctx, name)`, return the matching tool or `(nil, nil)` for an unknown name so the next resolver can try. Propagate real failures.

## Verify

Run the [offline example](references/activation_test.go) from the repository root. It checks that discovery has not run at the first model request, the calculator becomes visible on the next request, and the tool returns the expected result.

```sh
go test -race ./.agents/skills/blades-plugin/references/activation_test.go
```

When changing runtime behavior, cover premature calls and compaction in [agent tests](../../../tests/agent/activator_test.go) and resolver or namespace interactions in [plugin tests](../../../tests/plugin/regression_test.go).

```sh
go test -race ./plugin/... ./tests/agent ./tests/plugin
```
