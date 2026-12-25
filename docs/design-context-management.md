---
type: design
title: Context Management
date: 2026-05-18
status: current
parent: design-agent-framework.md
related: [design-event-agent-loop.md, design-compact.md, design-memory.md, design-prompt.md, design-plugin.md]
tags: [agentos, context, compact, memory, budget]
---

# Context Management

## Overview

The default Agent uses a private `contextBuilder` to assemble one request and one tool execution plan per turn. Configure compaction with these agent options.

```go
agent, err := blades.NewAgent("assistant",
    blades.WithModel(provider),
    blades.WithCompact(compact.NewWindow(compact.WithMaxMessages(80))),
    blades.WithContextWindow(model.ContextWindow{MaxTokens: 128_000, OutputTokens: 8_192}),
    blades.WithTokenCounter(counter),
)
```

The example shows the default context window. The default counter is `model.ApproxTokenCounter`. A compactor must be configured for the agent to check the threshold. The threshold triggers compaction and imposes no hard limit on the final request.

## Token counting

Request token counting belongs to `model/`:

```go
type TokenCounter interface {
    CountTokens(ctx context.Context, req *Request) (TokenCount, error)
}

type TokenCount struct {
    Input    int64
    System   int64
    Messages int64
    Tools    int64
}

// Total returns Input if set, otherwise the sum of sub-segments.
func (c TokenCount) Total() int64

// HasSegments reports whether per-segment breakdown is available.
func (c TokenCount) HasSegments() bool
```

The counter sees the system prompt, injected messages, planned tool schemas and request options available before compaction. The agent adds tool anchors after choosing the final plan. A compactor receives the same counter through `compact.Request.TokenCounter` and can count messages separately.

## Pipeline

1. Refresh the tool list if the resolver implements `tools.DynamicResolver`. Read the session history and build `Request.System` from agent prompts and plugin instructions.
2. Apply [plugin context injectors](design-plugin.md) to the message view. Run the turn planners in registration order to determine the visible tools, resolver and anchors.
3. With a compactor configured, compare the request estimate with `ContextWindow.Threshold()`. A positive threshold triggers compaction only when the estimate exceeds it. A zero threshold invokes the compactor every turn without counting first.
4. Pass the original session snapshot to `Compactor.Compact`. If compaction ran, inject context and plan tools again on its output. Otherwise reuse the first view and plan.
5. Attach the final tool schemas and anchors to the request. The loop retains the corresponding tools and resolver for this wave. `BeforeModel` can edit the outgoing request. The loop does not count tokens or run planners again after that hook.

The built-in injectors and compactors leave the session transcript intact. Custom injectors should copy messages and parts before modifying them. The loop commits the assistant response and any tool results to the session after execution.

## Summary Requests

`compact.NewModelSummarizer(provider, ...)` calls `model.Provider.Generate` directly. Summary requests run without tools, an Agent loop, session writes or recursive compaction.

```go
compact.NewSummarize(
    compact.WithSummarizer(compact.NewModelSummarizer(summaryProvider)),
)
```
