# Anthropic Provider

This package adapts Claude Messages API responses to the Blades `model.Provider` protocol.

## Basic Usage

```go
provider := anthropic.NewModel("claude-sonnet-4-20250514",
    anthropic.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")),
    anthropic.WithParallelToolCalls(true),
)

req := &model.Request{
    System: "You are a concise assistant.",
    Messages: []*model.Message{
        {
            Role:  model.RoleUser,
            Parts: []content.Part{content.Text{Text: "What is the capital of France?"}},
        },
    },
}

resp, err := provider.Generate(ctx, req)
```

## Streaming

```go
for chunk, err := range provider.Stream(ctx, req) {
    if err != nil {
        return err
    }
    for _, part := range chunk.Parts {
        if text, ok := part.(content.Text); ok {
            fmt.Print(text.Text)
        }
    }
}
```

## Tool Calls

Tool schemas are supplied on `model.Request.Tools`. Claude tool-use blocks are converted to `content.ToolUse`; tool results should be sent back as a `model.RoleTool` message containing `content.ToolResult`.

When used through `blades.NewAgent`, the Agent Loop handles this cycle:

1. stream Claude response chunks;
2. collect `content.ToolUse` parts from the assistant message;
3. run independent calls concurrently and scheduled calls in order within each lane;
4. append ordered `content.ToolResult` parts to the session;
5. end the current turn and continue with the next turn/model call.

`WithParallelToolCalls(false)` maps to Claude `tool_choice.auto.disable_parallel_tool_use=true`. The Agent Loop does not inspect this option; it executes the tool wave returned by the model.

Completed streamed tool input is syntax-checked and semantically repaired by default before a `content.ToolUse` is emitted. Disable repair to retain strict rejection:

```go
provider := anthropic.NewModel("claude-sonnet-4-20250514",
    anthropic.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")),
    anthropic.WithToolInputJSONRepairer(nil),
)
```

The provider-neutral [`github.com/go-kratos/blades/jsonrepair`](../../jsonrepair) package uses only the Go standard library. `jsonrepair.New()` returns the package's sole `PermissiveEngine`, which preserves valid JSON byte-for-byte and reports malformed recovery as a whole-document rewrite. Recovery can normalize or discard malformed syntax. Use `WithToolInputJSONRepairer` to supply an engine with custom limits; passing nil disables repair. It cannot reconstruct content that was never sent, so normal schema, policy, and authorization checks still apply.

At clean stream EOF, the provider automatically finalizes an accumulated tool input block even if `content_block_stop` was not received. The default repairer can close truncated strings and containers at that boundary. With `WithToolInputJSONRepairer(nil)`, malformed EOF input remains a strict validation error.

An EOF-truncated tool argument may be semantically incomplete even after its JSON syntax is repaired. Ensure the surrounding tool schema and policy can safely review or reject the recovered call.

## Request Options

Provider defaults are configured on `NewModel` with functional options. Request-level hints can still be supplied with `model.Request.Options` and override provider defaults by option type.

The default `max_tokens` is 4096. Set a positive `anthropic.WithMaxOutputTokens(n)` on the provider or a positive `model.Sampling.MaxTokens` on a request. The request value takes precedence. Configure extended thinking with `Config.Thinking`. This adapter ignores `model.ReasoningEffort`.

```go
provider := anthropic.NewModel("claude-sonnet-4-20250514",
    anthropic.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")),
    anthropic.WithParallelToolCalls(false),
)

req.Options = []model.Option{
    model.ParallelToolCalls{Enabled: true},
}
```

## Feature Gates (Prompt Caching & Inline Tool Anchoring)

Each `NewModel` instance evaluates its own gates, which default to off.

`model.FeaturePromptCache` or `Config.CacheControl` adds ephemeral `cache_control` breakpoints to the last system block, last baseline tool and last message block when present. Use `model.CacheHint.TTL` to request `5m` or `1h` by scope. A one-hour message TTL also extends the tool and system TTLs. A one-hour tool TTL extends the system TTL.

`model.FeatureInlineTools` enables `tool_addition` by default. A recognized `anthropic.WithToolAnchoring` mode overrides this gate. Both inline modes rely on `model.ResolveToolAnchors` to match calls and results. Unmatched tools stay at the top level, as do all tools if the baseline would be empty.

| Messages mode | Encoding |
| --- | --- |
| `ToolAnchoringToolAddition` | Adds `anthropic-beta: inline-tools-2026-09-15` and inserts a system message with `tool_addition` blocks after the anchored result |
| `ToolAnchoringToolsAdded` | Appends `<tools_added>` to the matching `tool_result` text without adding the beta header |
| `ToolAnchoringOff` | Sends the full top-level tool list |

In `tool_addition` mode, a result followed by a non-assistant message causes the whole request to fall back to top-level tools. If the added message is last and caching is enabled, the last addition receives the message breakpoint.

```go
provider := anthropic.NewModel("claude-sonnet-4-6",
    anthropic.WithFeatures(map[string]bool{
        model.FeaturePromptCache: true,
        model.FeatureInlineTools: true,
    }),
)
```
