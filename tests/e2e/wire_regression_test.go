package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/contrib/anthropic"
	"github.com/go-kratos/blades/contrib/openai"
	"github.com/go-kratos/blades/event"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/go-kratos/blades/tools"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type e2eFuncTool struct {
	name   string
	desc   string
	schema *jsonschema.Schema
	fn     func(ctx context.Context, input json.RawMessage) (*tools.Result, error)
}

func (t e2eFuncTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        t.name,
		Description: t.desc,
		InputSchema: t.schema,
	}
}

func (t e2eFuncTool) Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	return t.fn(ctx, input)
}

type capturedHTTPRequest struct {
	header http.Header
	body   []byte
}

type wireRecorder struct {
	mu   sync.Mutex
	reqs []capturedHTTPRequest
}

func (r *wireRecorder) record(req *http.Request) []byte {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, capturedHTTPRequest{
		header: req.Header.Clone(),
		body:   body,
	})
	return body
}

func (r *wireRecorder) list() []capturedHTTPRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]capturedHTTPRequest(nil), r.reqs...)
}

func runSinglePrompt(ctx context.Context, agent blades.Agent, prompt string) (string, error) {
	in := make(chan event.Input, 1)
	in <- event.NewPrompt(prompt)
	close(in)
	outCh, err := agent.Run(ctx, in)
	if err != nil {
		return "", err
	}
	var lastText string
	for ev := range outCh {
		if errEv, ok := ev.(event.Error); ok {
			return "", errEv.Err
		}
		if te, ok := ev.(event.TurnEnd); ok {
			if te.Err != nil {
				return "", te.Err
			}
			lastText = te.Text()
		}
	}
	return lastText, nil
}

func buildTestActivatorWithGitHub(ghCounter *atomic.Int32) *activator.Plugin {
	ghTool := e2eFuncTool{
		name: "list_prs",
		desc: "List pull requests in a repository",
		schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"repo": {Type: "string", Description: "owner/repo"},
			},
		},
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			ghCounter.Add(1)
			repo := gjson.GetBytes(input, "repo").Str
			return tools.TextResult(fmt.Sprintf("PR #269 open in %s", repo)), nil
		},
	}
	ghPlugin := plugin.New(
		"github",
		plugin.WithDisplayName("GitHub"),
		plugin.WithDescription("GitHub PR and issue operations"),
		plugin.WithInstruction("Always pass owner/repo in repo."),
		plugin.WithTools(ghTool),
	)
	return activator.NewPlugin([]plugin.Plugin{ghPlugin}, activator.WithAnchorInstructions(true))
}

func buildTestActivatorWithPromptOnlyAndGitHub(ghCounter *atomic.Int32) *activator.Plugin {
	stylePlugin := plugin.New(
		"style-guide",
		plugin.WithDisplayName("Style Guide"),
		plugin.WithDescription("Formatting rules for status summaries"),
		plugin.WithInstruction("Prefix summary with [STYLE-771]."),
	)
	ghTool := e2eFuncTool{
		name: "list_prs",
		desc: "List pull requests in a repository",
		schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"repo": {Type: "string", Description: "owner/repo"},
			},
		},
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			if ghCounter != nil {
				ghCounter.Add(1)
			}
			repo := gjson.GetBytes(input, "repo").Str
			return tools.TextResult(fmt.Sprintf("PR #269 open in %s", repo)), nil
		},
	}
	ghPlugin := plugin.New(
		"github",
		plugin.WithDisplayName("GitHub"),
		plugin.WithDescription("GitHub PR and issue operations"),
		plugin.WithInstruction("Always pass owner/repo in repo."),
		plugin.WithTools(ghTool),
	)
	return activator.NewPlugin([]plugin.Plugin{stylePlugin, ghPlugin}, activator.WithAnchorInstructions(true))
}

func TestFullStackWirePromptOnlyPluginActivatorAcrossProtocols(t *testing.T) {
	t.Parallel()

	const (
		styleInstruction = "Prefix summary with [STYLE-771]."
		ghInstruction    = "Always pass owner/repo in repo."
	)
	gates, err := model.ParseFeatureGates("PromptCache=true,InlineTools=true,ToolNamespace=true")
	require.NoError(t, err)

	t.Run("openai_chat_pure_and_mixed", func(t *testing.T) {
		t.Parallel()

		t.Run("pure_prompt_only", func(t *testing.T) {
			t.Parallel()
			var (
				turn atomic.Int32
				rec  wireRecorder
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				w.Header().Set("Content-Type", "text/event-stream")
				if turn.Add(1) == 1 {
					writeOpenAIChatToolSSE(w, "call_act_style", "activator____activate_plugins", `{"identifiers":["style-guide"],"reason":"format summary"}`)
					return
				}
				writeOpenAIChatTextSSE(w, "[STYLE-771] Summary ready.")
			}))
			defer srv.Close()

			provider := openai.NewChat("gpt-test", openai.WithBaseURL(srv.URL), openai.WithAPIKey("test-key"), openai.WithChatFeatures(gates))
			agent, err := blades.NewAgent("assistant", blades.WithModel(provider), blades.WithFeatures(gates), blades.WithPlugins(buildTestActivatorWithPromptOnlyAndGitHub(nil)))
			require.NoError(t, err)

			reply, err := runSinglePrompt(context.Background(), agent, "Write summary")
			require.NoError(t, err)
			assert.Equal(t, "[STYLE-771] Summary ready.", reply)

			reqs := rec.list()
			require.Len(t, reqs, 2)
			assert.Equal(t, gjson.GetBytes(reqs[0].body, "tools").Raw, gjson.GetBytes(reqs[1].body, "tools").Raw)
			assert.Equal(t, gjson.GetBytes(reqs[0].body, "messages.0").Raw, gjson.GetBytes(reqs[1].body, "messages.0").Raw)
			assert.Equal(t, gjson.GetBytes(reqs[0].body, "messages.1").Raw, gjson.GetBytes(reqs[1].body, "messages.1").Raw)

			toolMsg := gjson.GetBytes(reqs[1].body, "messages.3.content").Str
			assert.NotContains(t, toolMsg, "<tools_added>")
			assert.Contains(t, toolMsg, `"tools":[]`)
			assert.Equal(t, 1, strings.Count(toolMsg, styleInstruction))
		})

		t.Run("mixed_prompt_and_tool", func(t *testing.T) {
			t.Parallel()
			var (
				turn      atomic.Int32
				ghInvoked atomic.Int32
				rec       wireRecorder
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				w.Header().Set("Content-Type", "text/event-stream")
				switch turn.Add(1) {
				case 1:
					writeOpenAIChatToolSSE(w, "call_act_mix", "activator____activate_plugins", `{"identifiers":["style-guide","github"],"reason":"format PR summary"}`)
				case 2:
					writeOpenAIChatToolSSE(w, "call_gh_mix", "github____list_prs", `{"repo":"go-kratos/blades"}`)
				default:
					writeOpenAIChatTextSSE(w, "[STYLE-771] PR #269 is open.")
				}
			}))
			defer srv.Close()

			provider := openai.NewChat("gpt-test", openai.WithBaseURL(srv.URL), openai.WithAPIKey("test-key"), openai.WithChatFeatures(gates))
			agent, err := blades.NewAgent("assistant", blades.WithModel(provider), blades.WithFeatures(gates), blades.WithPlugins(buildTestActivatorWithPromptOnlyAndGitHub(&ghInvoked)))
			require.NoError(t, err)

			reply, err := runSinglePrompt(context.Background(), agent, "Summarize open PRs")
			require.NoError(t, err)
			assert.Equal(t, "[STYLE-771] PR #269 is open.", reply)
			assert.Equal(t, int32(1), ghInvoked.Load())

			reqs := rec.list()
			require.Len(t, reqs, 3)
			toolMsg := gjson.GetBytes(reqs[1].body, "messages.3.content").Str
			assert.Contains(t, toolMsg, "<tools_added>")
			assert.Contains(t, toolMsg, `"name":"github____list_prs"`)
			assert.Equal(t, 1, strings.Count(toolMsg, styleInstruction))
			assert.Equal(t, 1, strings.Count(toolMsg, ghInstruction))
		})
	})

	t.Run("openai_responses_pure_prompt_only", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []openai.ResponsesToolAnchoringMode{
			openai.ResponsesToolAnchoringAdditionalTools,
			openai.ResponsesToolAnchoringToolsAdded,
		} {
			t.Run(string(mode), func(t *testing.T) {
				t.Parallel()
				var (
					turn atomic.Int32
					rec  wireRecorder
				)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					rec.record(r)
					w.Header().Set("Content-Type", "text/event-stream")
					if turn.Add(1) == 1 {
						writeOpenAIResponsesToolSSE(w, "call_act_resp", "activator____activate_plugins", `{"identifiers":["style-guide"],"reason":"format summary"}`)
						return
					}
					writeOpenAIResponsesTextSSE(w, "[STYLE-771] Responses summary.")
				}))
				defer srv.Close()

				provider := openai.NewResponses(
					"gpt-5-test",
					openai.WithResponsesBaseURL(srv.URL),
					openai.WithResponsesAPIKey("test-key"),
					openai.WithResponsesFeatures(gates),
					openai.WithResponsesToolAnchoring(mode),
				)
				agent, err := blades.NewAgent("assistant", blades.WithModel(provider), blades.WithFeatures(gates), blades.WithPlugins(buildTestActivatorWithPromptOnlyAndGitHub(nil)))
				require.NoError(t, err)

				reply, err := runSinglePrompt(context.Background(), agent, "Write summary")
				require.NoError(t, err)
				assert.Equal(t, "[STYLE-771] Responses summary.", reply)

				reqs := rec.list()
				require.Len(t, reqs, 2)
				assert.Equal(t, gjson.GetBytes(reqs[0].body, "tools").Raw, gjson.GetBytes(reqs[1].body, "tools").Raw)
				assert.Equal(t, gjson.GetBytes(reqs[0].body, "instructions").Str, gjson.GetBytes(reqs[1].body, "instructions").Str)
				rawInput := gjson.GetBytes(reqs[1].body, "input").Raw
				assert.NotContains(t, rawInput, `"additional_tools"`)
				assert.NotContains(t, rawInput, "<tools_added>")
				assert.Contains(t, rawInput, styleInstruction)
			})
		}
	})

	t.Run("anthropic_pure_and_mixed", func(t *testing.T) {
		t.Parallel()

		t.Run("pure_prompt_only_no_beta_header", func(t *testing.T) {
			t.Parallel()
			var (
				turn atomic.Int32
				rec  wireRecorder
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				w.Header().Set("Content-Type", "text/event-stream")
				if turn.Add(1) == 1 {
					writeAnthropicToolSSE(w, "toolu_act_pure", "activator____activate_plugins", `{"identifiers":["style-guide"],"reason":"format summary"}`)
					return
				}
				writeAnthropicTextSSE(w, "[STYLE-771] Claude summary.")
			}))
			defer srv.Close()

			provider := anthropic.NewModel(
				"claude-sonnet-4-5",
				anthropic.WithBaseURL(srv.URL),
				anthropic.WithAPIKey("test-key"),
				anthropic.WithFeatures(gates),
				anthropic.WithToolAnchoring(anthropic.ToolAnchoringToolAddition),
			)
			agent, err := blades.NewAgent("assistant", blades.WithModel(provider), blades.WithFeatures(gates), blades.WithPlugins(buildTestActivatorWithPromptOnlyAndGitHub(nil)))
			require.NoError(t, err)

			reply, err := runSinglePrompt(context.Background(), agent, "Write summary")
			require.NoError(t, err)
			assert.Equal(t, "[STYLE-771] Claude summary.", reply)

			reqs := rec.list()
			require.Len(t, reqs, 2)
			assert.Equal(t, gjson.GetBytes(reqs[0].body, "tools").Raw, gjson.GetBytes(reqs[1].body, "tools").Raw)
			assert.NotContains(t, strings.Join(reqs[1].header.Values("Anthropic-Beta"), ","), "inline-tools-2026-09-15")
			assert.NotContains(t, string(reqs[1].body), `"tool_addition"`)
			toolResultTxt := gjson.GetBytes(reqs[1].body, "messages.2.content.0.content.0.text").Str
			assert.Contains(t, toolResultTxt, `"tools":[]`)
			assert.Equal(t, 1, strings.Count(toolResultTxt, styleInstruction))
		})

		t.Run("mixed_prompt_and_tool_addition", func(t *testing.T) {
			t.Parallel()
			var (
				turn      atomic.Int32
				ghInvoked atomic.Int32
				rec       wireRecorder
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				w.Header().Set("Content-Type", "text/event-stream")
				switch turn.Add(1) {
				case 1:
					writeAnthropicToolSSE(w, "toolu_act_mix", "activator____activate_plugins", `{"identifiers":["style-guide","github"],"reason":"format PR summary"}`)
				case 2:
					writeAnthropicToolSSE(w, "toolu_gh_mix", "github____list_prs", `{"repo":"go-kratos/blades"}`)
				default:
					writeAnthropicTextSSE(w, "[STYLE-771] Anthropic PR #269 is open.")
				}
			}))
			defer srv.Close()

			provider := anthropic.NewModel(
				"claude-sonnet-4-5",
				anthropic.WithBaseURL(srv.URL),
				anthropic.WithAPIKey("test-key"),
				anthropic.WithFeatures(gates),
				anthropic.WithToolAnchoring(anthropic.ToolAnchoringToolAddition),
			)
			agent, err := blades.NewAgent("assistant", blades.WithModel(provider), blades.WithFeatures(gates), blades.WithPlugins(buildTestActivatorWithPromptOnlyAndGitHub(&ghInvoked)))
			require.NoError(t, err)

			reply, err := runSinglePrompt(context.Background(), agent, "Summarize open PRs")
			require.NoError(t, err)
			assert.Equal(t, "[STYLE-771] Anthropic PR #269 is open.", reply)
			assert.Equal(t, int32(1), ghInvoked.Load())

			reqs := rec.list()
			require.Len(t, reqs, 3)
			bodyStr := string(reqs[1].body)
			assert.Contains(t, strings.Join(reqs[1].header.Values("Anthropic-Beta"), ","), "inline-tools-2026-09-15")
			assert.Contains(t, bodyStr, `"tool_addition"`)
			assert.Equal(t, 1, strings.Count(bodyStr, styleInstruction))
			assert.Equal(t, 1, strings.Count(bodyStr, ghInstruction))
		})
	})
}

func TestFullStackWireOpenAIChatActivatorAndInlineTools(t *testing.T) {
	t.Parallel()

	var (
		turn      atomic.Int32
		ghInvoked atomic.Int32
		rec       wireRecorder
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		step := turn.Add(1)
		switch step {
		case 1:
			writeOpenAIChatToolSSE(w, "call_act_1", "activator____activate_plugins", `{"identifiers":["github"],"reason":"list open PRs"}`)
		case 2:
			writeOpenAIChatToolSSE(w, "call_gh_1", "github____list_prs", `{"repo":"go-kratos/blades"}`)
		default:
			writeOpenAIChatTextSSE(w, "PR #269 is open.")
		}
	}))
	defer srv.Close()

	gates, err := model.ParseFeatureGates("PromptCache=true,InlineTools=true,ToolNamespace=true")
	require.NoError(t, err)

	provider := openai.NewChat(
		"gpt-test",
		openai.WithBaseURL(srv.URL),
		openai.WithAPIKey("test-key"),
		openai.WithChatFeatures(gates),
	)
	pingTool := e2eFuncTool{
		name:   "ping",
		desc:   "Health check",
		schema: &jsonschema.Schema{Type: "object"},
		fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
			return tools.TextResult("pong"), nil
		},
	}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithTools(pingTool),
		blades.WithPlugins(buildTestActivatorWithGitHub(&ghInvoked)),
	)
	require.NoError(t, err)

	reply, err := runSinglePrompt(context.Background(), agent, "Check open PRs")
	require.NoError(t, err)
	assert.Equal(t, "PR #269 is open.", reply)
	assert.Equal(t, int32(1), ghInvoked.Load())

	reqs := rec.list()
	require.Len(t, reqs, 3)

	assert.Equal(t, gjson.GetBytes(reqs[0].body, "tools").Raw, gjson.GetBytes(reqs[1].body, "tools").Raw)
	assert.Equal(t, gjson.GetBytes(reqs[0].body, "messages.0").Raw, gjson.GetBytes(reqs[1].body, "messages.0").Raw)
	assert.Equal(t, gjson.GetBytes(reqs[0].body, "messages.1").Raw, gjson.GetBytes(reqs[1].body, "messages.1").Raw)

	sysText := gjson.GetBytes(reqs[0].body, "messages.0.content.0.text").Str
	assert.Contains(t, sysText, `<plugins description="The plugins you can use below">`)
	assert.Contains(t, sysText, `<plugin name="activator">`)
	assert.Contains(t, sysText, `Use activator____activate_plugins`)

	userText := gjson.GetBytes(reqs[0].body, "messages.1.content.0.text").Str
	assert.Contains(t, userText, `<available_plugins`)
	assert.Contains(t, userText, `Call activator____activate_plugins`)
	assert.Contains(t, userText, `identifier="github"`)

	cacheKey0 := gjson.GetBytes(reqs[0].body, "prompt_cache_key").Str
	assert.NotEmpty(t, cacheKey0)
	assert.Equal(t, cacheKey0, gjson.GetBytes(reqs[1].body, "prompt_cache_key").Str)
	assert.Equal(t, "thinking:"+`activator____activate_plugins`, gjson.GetBytes(reqs[1].body, "messages.2.reasoning_content").Str)

	toolMsgContent := gjson.GetBytes(reqs[1].body, "messages.3.content").Str
	assert.Contains(t, toolMsgContent, "<tools_added>")
	assert.Contains(t, toolMsgContent, `"name":"github____list_prs"`)
	assert.Equal(t, 1, strings.Count(toolMsgContent, "Always pass owner/repo in repo."))
}

func TestOpenAIResponsesUnfinishedCallsDoNotRunTools(t *testing.T) {
	t.Parallel()

	t.Run("missing response terminal event", func(t *testing.T) {
		testUnfinishedResponse(t, io.ErrUnexpectedEOF,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","status":"completed","arguments":"{}"}}`)
	})
	t.Run("explicitly incomplete tool call", func(t *testing.T) {
		testUnfinishedResponse(t, nil,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","status":"incomplete","arguments":"{}"}}`,
			`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`)
	})
}

func testUnfinishedResponse(t *testing.T, wantErr error, events ...string) {
	t.Helper()

	var requests, calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if requests.Add(1) > 1 {
			writeOpenAIResponsesTextSSE(w, "done")
			return
		}
		for _, event := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer srv.Close()

	tool := e2eFuncTool{
		name:   "lookup",
		schema: &jsonschema.Schema{Type: "object"},
		fn: func(context.Context, json.RawMessage) (*tools.Result, error) {
			calls.Add(1)
			return tools.TextResult("found"), nil
		},
	}
	provider := openai.NewResponses("gpt-test",
		openai.WithResponsesBaseURL(srv.URL),
		openai.WithResponsesAPIKey("test-key"),
	)
	agent, err := blades.NewAgent("assistant", blades.WithModel(provider), blades.WithTools(tool))
	require.NoError(t, err)

	_, err = runSinglePrompt(t.Context(), agent, "Look it up")
	assert.ErrorIs(t, err, wantErr)
	assert.Zero(t, calls.Load())
	assert.Equal(t, int32(1), requests.Load())
}

func TestFullStackWireOpenAIResponsesAnchoringModes(t *testing.T) {
	t.Parallel()

	for _, mode := range []openai.ResponsesToolAnchoringMode{
		openai.ResponsesToolAnchoringAdditionalTools,
		openai.ResponsesToolAnchoringToolSearch,
		openai.ResponsesToolAnchoringToolsAdded,
	} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()

			var (
				turn      atomic.Int32
				ghInvoked atomic.Int32
				rec       wireRecorder
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				w.Header().Set("Content-Type", "text/event-stream")
				step := turn.Add(1)
				switch step {
				case 1:
					writeOpenAIResponsesToolSSE(w, "call_act_1", "activator____activate_plugins", `{"identifiers":["github"],"reason":"list open PRs"}`)
				case 2:
					writeOpenAIResponsesToolSSE(w, "call_gh_1", "github____list_prs", `{"repo":"go-kratos/blades"}`)
				default:
					writeOpenAIResponsesTextSSE(w, "Responses PR #269 is open.")
				}
			}))
			defer srv.Close()

			gates, err := model.ParseFeatureGates("PromptCache=true,InlineTools=true,ToolNamespace=true")
			require.NoError(t, err)

			provider := openai.NewResponses(
				"gpt-5-test",
				openai.WithResponsesBaseURL(srv.URL),
				openai.WithResponsesAPIKey("test-key"),
				openai.WithResponsesFeatures(gates),
				openai.WithResponsesToolAnchoring(mode),
			)
			agent, err := blades.NewAgent(
				"assistant",
				blades.WithModel(provider),
				blades.WithFeatures(gates),
				blades.WithPlugins(buildTestActivatorWithGitHub(&ghInvoked)),
			)
			require.NoError(t, err)

			reply, err := runSinglePrompt(context.Background(), agent, "List PRs")
			require.NoError(t, err)
			assert.Equal(t, "Responses PR #269 is open.", reply)
			assert.Equal(t, int32(1), ghInvoked.Load())

			reqs := rec.list()
			require.Len(t, reqs, 3)
			assert.Equal(t, gjson.GetBytes(reqs[0].body, "tools").Raw, gjson.GetBytes(reqs[1].body, "tools").Raw)
			assert.Equal(t, gjson.GetBytes(reqs[0].body, "instructions").Str, gjson.GetBytes(reqs[1].body, "instructions").Str)
			respCacheKey := gjson.GetBytes(reqs[0].body, "prompt_cache_key").Str
			assert.NotEmpty(t, respCacheKey)
			assert.Equal(t, respCacheKey, gjson.GetBytes(reqs[1].body, "prompt_cache_key").Str)

			rawInput1 := gjson.GetBytes(reqs[1].body, "input").Raw
			switch mode {
			case openai.ResponsesToolAnchoringAdditionalTools:
				assert.Contains(t, rawInput1, `"additional_tools"`)
				assert.Contains(t, rawInput1, `"github____list_prs"`)
			case openai.ResponsesToolAnchoringToolSearch:
				assert.Contains(t, rawInput1, `"tool_search_call"`)
				assert.Contains(t, rawInput1, `"tool_search_output"`)
				assert.Contains(t, rawInput1, `"defer_loading":true`)
			case openai.ResponsesToolAnchoringToolsAdded:
				assert.Contains(t, rawInput1, `<tools_added>`)
				assert.Contains(t, rawInput1, `\"name\":\"github____list_prs\"`)
				assert.NotContains(t, rawInput1, `"additional_tools"`)
			}
		})
	}
}

func TestFullStackWireAnthropicActivatorInlineToolsAndPromptCache(t *testing.T) {
	t.Parallel()

	for _, mode := range []anthropic.ToolAnchoringMode{
		anthropic.ToolAnchoringToolAddition,
		anthropic.ToolAnchoringToolsAdded,
	} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()

			var (
				turn      atomic.Int32
				ghInvoked atomic.Int32
				rec       wireRecorder
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				w.Header().Set("Content-Type", "text/event-stream")
				step := turn.Add(1)
				switch step {
				case 1:
					writeAnthropicToolSSE(w, "toolu_act_1", "activator____activate_plugins", `{"identifiers":["github"],"reason":"list open PRs"}`)
				case 2:
					writeAnthropicToolSSE(w, "toolu_gh_1", "github____list_prs", `{"repo":"go-kratos/blades"}`)
				default:
					writeAnthropicTextSSE(w, "Anthropic PR #269 is open.")
				}
			}))
			defer srv.Close()

			gates, err := model.ParseFeatureGates("PromptCache=true,InlineTools=true,ToolNamespace=true")
			require.NoError(t, err)

			provider := anthropic.NewModel(
				"claude-sonnet-4-5",
				anthropic.WithBaseURL(srv.URL),
				anthropic.WithAPIKey("test-key"),
				anthropic.WithFeatures(gates),
				anthropic.WithToolAnchoring(mode),
			)
			agent, err := blades.NewAgent(
				"assistant",
				blades.WithModel(provider),
				blades.WithFeatures(gates),
				blades.WithPlugins(buildTestActivatorWithGitHub(&ghInvoked)),
			)
			require.NoError(t, err)

			reply, err := runSinglePrompt(context.Background(), agent, "List PRs")
			require.NoError(t, err)
			assert.Equal(t, "Anthropic PR #269 is open.", reply)
			assert.Equal(t, int32(1), ghInvoked.Load())

			reqs := rec.list()
			require.Len(t, reqs, 3)
			assert.Equal(t, gjson.GetBytes(reqs[0].body, "tools").Raw, gjson.GetBytes(reqs[1].body, "tools").Raw)

			switch mode {
			case anthropic.ToolAnchoringToolAddition:
				assert.Contains(t, strings.Join(reqs[1].header.Values("Anthropic-Beta"), ","), "inline-tools-2026-09-15")
				assert.Contains(t, string(reqs[1].body), `"tool_addition"`)
				assert.Contains(t, string(reqs[1].body), `"github____list_prs"`)
			case anthropic.ToolAnchoringToolsAdded:
				assert.NotContains(t, strings.Join(reqs[1].header.Values("Anthropic-Beta"), ","), "inline-tools-2026-09-15")
				assert.NotContains(t, string(reqs[1].body), `"tool_addition"`)
				toolResultTxt := gjson.GetBytes(reqs[1].body, "messages.2.content.0.content.0.text").Str
				assert.Contains(t, toolResultTxt, "<tools_added>")
				assert.Contains(t, toolResultTxt, `"name":"github____list_prs"`)
				assert.Equal(t, 1, strings.Count(toolResultTxt, "Always pass owner/repo in repo."))
			}
		})
	}
}

func writeOpenAIChatToolSSE(w http.ResponseWriter, callID, toolName, argsJSON string) {
	chunk, _ := json.Marshal(map[string]any{
		"id":     "chatcmpl_1",
		"object": "chat.completion.chunk",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": "tool_calls",
			"delta": map[string]any{
				"reasoning_content": "thinking:" + toolName,
				"tool_calls": []map[string]any{{
					"index": 0,
					"id":    callID,
					"type":  "function",
					"function": map[string]any{
						"name":      toolName,
						"arguments": argsJSON,
					},
				}},
			},
		}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
}

func writeOpenAIChatTextSSE(w http.ResponseWriter, text string) {
	chunk, _ := json.Marshal(map[string]any{
		"id":     "chatcmpl_2",
		"object": "chat.completion.chunk",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": "stop",
			"delta": map[string]any{
				"content": text,
			},
		}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
}

func writeOpenAIResponsesToolSSE(w http.ResponseWriter, callID, toolName, argsJSON string) {
	item := map[string]any{
		"id":        "item_" + callID,
		"type":      "function_call",
		"call_id":   callID,
		"name":      toolName,
		"arguments": argsJSON,
	}
	doneEv, _ := json.Marshal(map[string]any{
		"type": "response.output_item.done",
		"item": item,
	})
	compEv, _ := json.Marshal(map[string]any{
		"type": "response.completed",
		"response": map[string]any{
			"id":     "resp_" + callID,
			"status": "completed",
			"output": []any{item},
		},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", doneEv, compEv)
}

func writeOpenAIResponsesTextSSE(w http.ResponseWriter, text string) {
	deltaEv, _ := json.Marshal(map[string]any{
		"type":  "response.output_text.delta",
		"delta": text,
	})
	compEv, _ := json.Marshal(map[string]any{
		"type": "response.completed",
		"response": map[string]any{
			"id":     "resp_text",
			"status": "completed",
			"output": []any{},
		},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", deltaEv, compEv)
}

func writeAnthropicToolSSE(w http.ResponseWriter, callID, toolName, argsJSON string) {
	deltaPayload, _ := json.Marshal(map[string]any{
		"type":  "content_block_delta",
		"index": 0,
		"delta": map[string]any{
			"type":         "input_json_delta",
			"partial_json": argsJSON,
		},
	})
	startPayload, _ := json.Marshal(map[string]any{
		"type":  "content_block_start",
		"index": 0,
		"content_block": map[string]any{
			"type":  "tool_use",
			"id":    callID,
			"name":  toolName,
			"input": map[string]any{},
		},
	})
	_, _ = fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", `{"message":{"content":[],"id":"msg_1","model":"claude-test","role":"assistant","stop_reason":null,"stop_sequence":null,"type":"message","usage":{"input_tokens":10,"output_tokens":0}},"type":"message_start"}`)
	_, _ = fmt.Fprintf(w, "event: content_block_start\ndata: %s\n\n", startPayload)
	_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", deltaPayload)
	_, _ = fmt.Fprintf(w, "event: content_block_stop\ndata: %s\n\n", `{"type":"content_block_stop","index":0}`)
	_, _ = fmt.Fprintf(w, "event: message_delta\ndata: %s\n\n", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":10,"output_tokens":12}}`)
	_, _ = fmt.Fprintf(w, "event: message_stop\ndata: %s\n\n", `{"type":"message_stop"}`)
}

func writeAnthropicTextSSE(w http.ResponseWriter, text string) {
	deltaPayload, _ := json.Marshal(map[string]any{
		"type":  "content_block_delta",
		"index": 0,
		"delta": map[string]any{
			"type": "text_delta",
			"text": text,
		},
	})
	_, _ = fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", `{"message":{"content":[],"id":"msg_2","model":"claude-test","role":"assistant","stop_reason":null,"stop_sequence":null,"type":"message","usage":{"input_tokens":15,"output_tokens":0}},"type":"message_start"}`)
	_, _ = fmt.Fprintf(w, "event: content_block_start\ndata: %s\n\n", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", deltaPayload)
	_, _ = fmt.Fprintf(w, "event: content_block_stop\ndata: %s\n\n", `{"type":"content_block_stop","index":0}`)
	_, _ = fmt.Fprintf(w, "event: message_delta\ndata: %s\n\n", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"input_tokens":15,"output_tokens":8}}`)
	_, _ = fmt.Fprintf(w, "event: message_stop\ndata: %s\n\n", `{"type":"message_stop"}`)
}
