# OpenAI Provider

This package adapts OpenAI-compatible chat, responses, image, and audio APIs to the Blades `model.Provider` protocol.

## Chat

```go
provider := openai.NewChat("gpt-5",
    openai.WithAPIKey(os.Getenv("OPENAI_API_KEY")),
    openai.WithParallelToolCalls(true),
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

Streaming uses the same request:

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

### Custom content parts

Applications and integration packages can implement `content.Part` with a
namespaced `ContentKind`. OpenAI-compatible extensions can register an encoder
without forking the provider:

```go
type videoURLPart struct {
    URL string
    FPS float64
}

func (videoURLPart) ContentKind() content.Kind { return "example.video_url" }

provider := openai.NewChat("compatible-model",
    openai.WithContentPartEncoders(openai.ChatContentPartEncoderFunc(
        func(part content.Part) (openaisdk.ChatCompletionContentPartUnionParam, bool, error) {
            video, ok := part.(videoURLPart)
            if !ok {
                return openaisdk.ChatCompletionContentPartUnionParam{}, false, nil
            }
            raw, err := json.Marshal(map[string]any{
                "type": "video_url",
                "video_url": map[string]any{"url": video.URL, "fps": video.FPS},
            })
            if err != nil {
                return openaisdk.ChatCompletionContentPartUnionParam{}, true, err
            }
            encoded := param.Override[openaisdk.ChatCompletionContentPartUnionParam](json.RawMessage(raw))
            return encoded, true, nil
        },
    )),
)
```

Encoders run in registration order before built-in conversion, so they can
also customize built-in parts. If neither a custom nor built-in encoder can
represent a user content part, request construction returns
`ErrUnsupportedContentPart` instead of silently dropping it. The Responses API
provides the equivalent `WithResponsesContentPartEncoders` option.

`WithParallelToolCalls(false)` maps to OpenAI `parallel_tool_calls=false`. The Agent Loop does not read this option; it only executes the tool calls the model actually returns.

Chat maps `reasoning_content` or `reasoning` from compatible responses and streaming deltas to `content.Thinking`. When replaying assistant history, Chat sends those parts as `reasoning_content`.

Chat tool-call arguments are syntax-checked and semantically repaired by default after all argument deltas have been accumulated. The default `jsonrepair.PermissiveEngine` can normalize or discard malformed syntax, while valid JSON remains byte-for-byte unchanged. Disable receive-side repair to retain strict rejection:

```go
provider := openai.NewChat("gpt-5",
    openai.WithToolInputJSONRepairer(nil),
)
```

Use `WithToolInputJSONRepairer` to supply a custom [`jsonrepair.Repairer`](../../jsonrepair), for example to set tighter resource limits. Passing nil disables repair.

## Responses

```go
provider := openai.NewResponses("gpt-5",
    openai.WithResponsesAPIKey(os.Getenv("OPENAI_API_KEY")),
    openai.WithResponsesParallelToolCalls(true),
)

resp, err := provider.Generate(ctx, req)
```

`NewResponses` uses the Responses API with Blades-managed full-history input by default. `WithResponsesPreviousResponseID` is available for explicit OpenAI server-side response chaining.

Responses function-call arguments use the same default-on repair behavior. The Responses API has a prefixed opt-out because its option type is separate:

```go
provider := openai.NewResponses("gpt-5",
    openai.WithResponsesToolInputJSONRepairer(nil),
)
```

Use `WithResponsesToolInputJSONRepairer` for a custom repairer; passing nil disables repair. Valid JSON is preserved byte-for-byte, and repaired inputs still pass through normal schema, policy, and authorization checks.

## Feature Gates & Responses Tool Anchoring

Each provider evaluates its own gates, which default to off. `model.FeaturePromptCache` maps the first nonempty `model.CacheHint.Key` to `prompt_cache_key`. Enable it on the agent with `blades.WithFeatures(gates)` as well to use the session ID as the key.

`model.FeatureInlineTools` enables `model.ResolveToolAnchors`. The provider keeps baseline tools at the top level. A tool whose first anchor lacks a matching call and result stays in the baseline. If the baseline would be empty, all tools stay at the top level.

Chat appends a `<tools_added>` block to the matching tool message. Responses uses `additional_tools` by default when inline tools are enabled. A recognized `WithResponsesToolAnchoring` mode overrides the provider gate in either direction.

| Responses mode | Encoding |
| --- | --- |
| `ResponsesToolAnchoringAdditionalTools` | A developer notice and an `additional_tools` item after the tool outputs |
| `ResponsesToolAnchoringToolSearch` | Synthetic client `tool_search_call` and `tool_search_output` items with `defer_loading: true` |
| `ResponsesToolAnchoringToolsAdded` | A `<tools_added>` block in the matching `function_call_output` text |
| `ResponsesToolAnchoringOff` | All tools in the top-level `tools` array |

Choose a format supported by the endpoint. Text declarations require a model that can call tools introduced in tool output. See the [provider configuration examples](../providers/doc.go).

```go
// Responses with additional_tools and cache key support
responsesProvider := openai.NewResponses("gpt-5.6",
    openai.WithResponsesFeatures(map[string]bool{
        model.FeaturePromptCache: true,
    }),
    openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringAdditionalTools),
)

// Responses relay using synthetic client tool_search_call / tool_search_output
relayResponsesProvider := openai.NewResponses("gpt-5.6",
    openai.WithResponsesBaseURL("https://relay.example.com/v1"),
    openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringToolSearch),
)

// Chat Completions using <tools_added>
gates, err := model.ParseFeatureGates("PromptCache=true,InlineTools=true")
if err != nil {
    return err
}
chatProvider := openai.NewChat("deepseek-chat",
    openai.WithChatFeatures(gates),
)
```

## Image

```go
provider := openai.NewImage("gpt-image-1", openai.ImageConfig{
    APIKey: os.Getenv("OPENAI_API_KEY"),
    Size:   "1024x1024",
})

resp, err := provider.Generate(ctx, &model.Request{
    Messages: []*model.Message{
        {
            Role:  model.RoleUser,
            Parts: []content.Part{content.Text{Text: "a watercolor painting of a cozy reading nook"}},
        },
    },
})
```

## Audio

```go
provider := openai.NewAudio("gpt-4o-mini-tts", openai.AudioConfig{
    APIKey:         os.Getenv("OPENAI_API_KEY"),
    Voice:          "alloy",
    ResponseFormat: "mp3",
})

resp, err := provider.Generate(ctx, &model.Request{
    Messages: []*model.Message{
        {
            Role:  model.RoleUser,
            Parts: []content.Part{content.Text{Text: "Hello from Blades audio!"}},
        },
    },
})
```
