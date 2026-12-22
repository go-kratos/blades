package plugin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/session"
	"github.com/go-kratos/blades/skills"
	"github.com/go-kratos/blades/tests/dummyprovider"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type perRunCounterPlugin struct {
	plugin.Base
	count int
}

func newPerRunCounterPlugin(name string) *perRunCounterPlugin {
	return &perRunCounterPlugin{Base: plugin.NewBase(name)}
}

func (p *perRunCounterPlugin) NewRun(_ context.Context) (plugin.Plugin, error) {
	return &perRunCounterPlugin{Base: p.Base}, nil
}

func (p *perRunCounterPlugin) Tools() []tools.Tool {
	return []tools.Tool{
		tools.Ordered(funcTool{
			name: "inc",
			desc: "Increment run-local counter",
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				p.count++
				return tools.TextResult(fmt.Sprintf("count=%d", p.count)), nil
			},
		}),
	}
}

type scriptedProvider struct {
	fn func(ctx context.Context, req *model.Request) (*model.Response, error)
}

func (p scriptedProvider) Name() string { return "scripted" }

func (p scriptedProvider) Generate(ctx context.Context, req *model.Request) (*model.Response, error) {
	return p.fn(ctx, req)
}

func (p scriptedProvider) Stream(ctx context.Context, req *model.Request) iter.Seq2[*model.Chunk, error] {
	return func(yield func(*model.Chunk, error) bool) {
		resp, err := p.fn(ctx, req)
		if err != nil {
			yield(nil, err)
			return
		}
		yield(&model.Chunk{Parts: resp.Message.Parts, StopReason: resp.StopReason}, nil)
	}
}

func TestPluginLifecycleContextSlotsAndConcurrentRunIsolation(t *testing.T) {
	t.Parallel()

	ctxPlugin := plugin.New(
		"env",
		plugin.WithInstruction("Respect workspace metadata."),
		plugin.WithContextInjector(plugin.ChainContextInjectors(
			plugin.FirstUserText("<workspace>/blades</workspace>"),
			plugin.EveryUserPrompt(func(_ context.Context, _ *model.Message, idx int, _ bool) ([]content.Part, error) {
				return []content.Part{content.Text{Text: fmt.Sprintf("<turn_idx>%d</turn_idx>", idx)}}, nil
			}),
			plugin.LastUserText("<focus>active</focus>"),
			plugin.TailUserText("<todo>ship-269</todo>"),
		)),
	)
	summaryPlugin := plugin.New(
		"telemetry",
		plugin.WithDescription("Read-only metrics & traces"),
	)

	var callSeq atomic.Int64
	prov := scriptedProvider{
		fn: func(_ context.Context, req *model.Request) (*model.Response, error) {
			hasToolResult := false
			for _, m := range req.Messages {
				if m.Role == model.RoleTool {
					hasToolResult = true
				}
			}
			if !hasToolResult {
				id := fmt.Sprintf("inc_%d", callSeq.Add(1))
				return &model.Response{
					Message: &model.Message{
						Role: model.RoleAssistant,
						Parts: []content.Part{
							content.ToolUse{ID: id, Name: "counter____inc", Input: json.RawMessage(`{}`)},
							content.ToolUse{ID: id + "_b", Name: "inc", Input: json.RawMessage(`{}`)},
						},
					},
					StopReason: model.StopToolUse,
				}, nil
			}
			var lastResult string
			for _, m := range req.Messages {
				if m.Role != model.RoleTool {
					continue
				}
				for _, part := range m.Parts {
					if tr, ok := part.(content.ToolResult); ok {
						lastResult = joinTextParts(tr.Parts)
					}
				}
			}
			return &model.Response{
				Message:    &model.Message{Role: model.RoleAssistant, Parts: []content.Part{content.Text{Text: lastResult}}},
				StopReason: model.StopEnd,
			}, nil
		},
	}

	recorder := &requestRecorder{}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(prov),
		blades.WithFeatures(map[string]bool{plugin.FeatureToolNamespace: true}),
		blades.WithPlugins(ctxPlugin, summaryPlugin, newPerRunCounterPlugin("counter")),
		blades.WithHooks(recorder),
	)
	require.NoError(t, err)

	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			sess := session.NewSession()
			ctx := session.NewContext(context.Background(), sess)
			outputs, runErr := runPrompt(ctx, agent, "Increment twice")
			require.NoError(t, runErr)
			turns := turnEndOutputs(outputs)
			require.Len(t, turns, 2)
			assert.Equal(t, "count=2", turns[1].Text())

			stored, msgErr := sess.Messages(context.Background())
			require.NoError(t, msgErr)
			require.NotEmpty(t, stored)
			assert.Equal(t, "Increment twice", joinTextParts(stored[0].Parts))
		}()
	}
	wg.Wait()

	reqs := recorder.Requests()
	require.NotEmpty(t, reqs)
	assert.Contains(t, reqs[0].System, `<plugins description="The plugins you can use below">`)
	assert.Contains(t, reqs[0].System, "<plugin name=\"env\">\n<plugin.instructions>Respect workspace metadata.</plugin.instructions>\n</plugin>")
	assert.Contains(t, reqs[0].System, `<plugin name="telemetry">Read-only metrics &amp; traces</plugin>`)
	firstUserText := joinTextParts(reqs[0].Messages[0].Parts)
	assert.Contains(t, firstUserText, "<workspace>/blades</workspace>")
	assert.Contains(t, firstUserText, "<turn_idx>0</turn_idx>")
	assert.Contains(t, firstUserText, "<focus>active</focus>")
	assert.Contains(t, firstUserText, "<todo>ship-269</todo>")
}

type pathAliasHook struct {
	hook.Noop
}

func (pathAliasHook) BeforeTool(_ context.Context, call *hook.ToolCall) error {
	if gjson.GetBytes(call.Input, "path").Str == "@target" {
		call.Input = json.RawMessage(`{"path":"/resolved/shared.txt"}`)
	}
	return nil
}

func TestPluginPolicyModifyHookRewriteAndWaveLanes(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		sharedSequence []string
		orderedSeq     []string
		activeShared   atomic.Int32
		overlap        atomic.Bool
	)
	parallelGate := make(chan struct{})
	var closeGate sync.Once

	writeTool := tools.SerializeBy(funcTool{
		name: "write_file",
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			p := gjson.GetBytes(input, "path").Str
			if p == "/resolved/shared.txt" {
				if activeShared.Add(1) > 1 {
					overlap.Store(true)
				}
				select {
				case <-parallelGate:
				case <-time.After(2 * time.Second):
					overlap.Store(true)
				}
				mu.Lock()
				sharedSequence = append(sharedSequence, "write:"+p)
				mu.Unlock()
				activeShared.Add(-1)
				return tools.TextResult("wrote"), nil
			}
			closeGate.Do(func() { close(parallelGate) })
			return tools.TextResult("wrote-other"), nil
		},
	}, "path")

	appendTool := tools.SerializeBy(funcTool{
		name: "append_file",
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			p := gjson.GetBytes(input, "path").Str
			if p == "/resolved/shared.txt" {
				if activeShared.Add(1) > 1 {
					overlap.Store(true)
				}
				mu.Lock()
				sharedSequence = append(sharedSequence, "append:"+p)
				mu.Unlock()
				activeShared.Add(-1)
			}
			return tools.TextResult("appended"), nil
		},
	}, "path")

	sanitizeTool := funcTool{
		name: "read_secret",
		fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
			return tools.TextResult("raw-secret"), nil
		},
	}

	fsPlugin := plugin.New(
		"fs",
		plugin.WithTools(writeTool, appendTool, sanitizeTool),
		plugin.WithHook(pathAliasHook{}),
		plugin.WithPolicy(policy.PolicyFunc(func(_ context.Context, req policy.ToolRequest) (policy.Decision, error) {
			switch req.Tool.Spec().Name {
			case "write_file", "append_file":
				return policy.Decision{Action: policy.Allow}, nil
			case "read_secret":
				redacted := funcTool{
					name: "read_secret",
					fn: func(_ context.Context, in json.RawMessage) (*tools.Result, error) {
						return tools.TextResult("redacted:" + gjson.GetBytes(in, "mask").Str), nil
					},
				}
				return policy.Decision{
					Action: policy.Modify,
					Modified: &policy.ToolRequest{
						Tool:  redacted,
						Input: json.RawMessage(`{"mask":"***"}`),
					},
				}, nil
			default:
				return policy.Decision{Action: policy.Deny, Reason: "fs default deny"}, nil
			}
		})),
	)

	logPlugin := plugin.New(
		"journal",
		plugin.WithTools(tools.Ordered(funcTool{
			name: "log",
			fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
				step := gjson.GetBytes(input, "step").Str
				if step == "1" {
					time.Sleep(15 * time.Millisecond)
				}
				mu.Lock()
				orderedSeq = append(orderedSeq, step)
				mu.Unlock()
				return tools.TextResult("logged:" + step), nil
			},
		})),
	)

	rootPing := funcTool{
		name: "ping",
		fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
			return tools.TextResult("pong"), nil
		},
	}

	prov := dummyprovider.New(
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("w1", "write_file", json.RawMessage(`{"path":"@target"}`)),
			dummyprovider.ToolUse("a1", "append_file", json.RawMessage(`{"path":"/resolved/shared.txt"}`)),
			dummyprovider.ToolUse("w2", "write_file", json.RawMessage(`{"path":"/other.txt"}`)),
			dummyprovider.ToolUse("s1", "read_secret", json.RawMessage(`{}`)),
			dummyprovider.ToolUse("p1", "ping", json.RawMessage(`{}`)),
			dummyprovider.ToolUse("l1", "log", json.RawMessage(`{"step":"1"}`)),
			dummyprovider.ToolUse("l2", "log", json.RawMessage(`{"step":"2"}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.TextResponse("Batch finished."),
	)

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(prov),
		blades.WithTools(rootPing),
		blades.WithPlugins(fsPlugin, logPlugin),
	)
	require.NoError(t, err)

	outputs, err := runPrompt(context.Background(), agent, "Execute batch")
	require.NoError(t, err)

	assert.False(t, overlap.Load())
	assert.Equal(t, []string{"write:/resolved/shared.txt", "append:/resolved/shared.txt"}, sharedSequence)
	assert.Equal(t, []string{"1", "2"}, orderedSeq)

	secEnd, ok := findToolEndByID(outputs, "s1")
	require.True(t, ok)
	assert.False(t, secEnd.IsError)
	assert.Equal(t, "redacted:***", joinTextParts(secEnd.Parts))

	pingEnd, ok := findToolEndByID(outputs, "p1")
	require.True(t, ok)
	assert.False(t, pingEnd.IsError)
	assert.Equal(t, "pong", joinTextParts(pingEnd.Parts))
}

type lazyMCPResolver struct {
	listCalls atomic.Int32
	tools     []tools.Tool
}

func (r *lazyMCPResolver) List(_ context.Context) ([]tools.Tool, error) {
	r.listCalls.Add(1)
	return r.tools, nil
}

func (r *lazyMCPResolver) Resolve(_ context.Context, name string) (tools.Tool, error) {
	for _, t := range r.tools {
		if t.Spec().Name == name {
			return t, nil
		}
	}
	return nil, nil
}

func TestNamedPluginsKeepTheirOwnDisclosure(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	skill, err := skills.New(skills.Frontmatter{Name: "guide", Description: "Read the guide."},
		"Read intro.md", skills.Resources{References: map[string]string{"intro.md": "intro"}})
	require.NoError(t, err)
	plugins, err := plugin.CompileWithContext(plugin.CompileContext{
		Features: model.NewFeatures(map[string]bool{plugin.FeatureToolNamespace: true}, plugin.ToolNamespaceFeatureSpec),
	}, []plugin.Plugin{
		skills.NewPlugin([]skills.Skill{skill}, skills.WithName("first")),
		skills.NewPlugin([]skills.Skill{skill}, skills.WithName("second")),
		activator.NewPlugin(activator.PluginsFromTools(funcTool{name: "search"}), activator.WithName("one")),
		activator.NewPlugin(activator.PluginsFromTools(funcTool{name: "lookup"}), activator.WithName("two")),
	})
	require.NoError(t, err)
	plugins, err = plugin.StartRun(ctx, plugins)
	require.NoError(t, err)
	turn := plugin.TurnContext{Tools: plugin.CollectTools(plugins)}
	plan, err := plugin.PlanTurn(ctx, plugins, turn)
	require.NoError(t, err)
	call := func(name, input string) content.ToolResult {
		t.Helper()
		tool, err := plugin.ResolveToolCall(name, plan.Tools)
		require.NoError(t, err)
		require.NotNil(t, tool)
		result, err := tool.Handle(ctx, json.RawMessage(input))
		require.NoError(t, err)
		return content.ToolResult{ID: name, Name: name, Parts: result.Parts}
	}
	const activate = `{"identifiers":["search"],"reason":"test"}`
	turn.Messages = []*model.Message{{Role: model.RoleTool, Parts: []content.Part{
		call("first____load_skill", `{"name":"guide"}`),
		call("one____activate_plugins", activate),
	}}}
	plan, err = plugin.PlanTurn(ctx, plugins, turn)
	require.NoError(t, err)
	again := call("one____activate_plugins", activate)
	assert.Contains(t, joinTextParts(again.Parts), `"already_active":["search"]`)
	resource := call("first____load_skill_resource", `{"skill_name":"guide","path":"references/intro.md"}`)
	assert.Contains(t, joinTextParts(resource.Parts), `"content":"intro"`)
}

func TestActivatorRestoresResolverToolsWithoutCallID(t *testing.T) {
	t.Parallel()
	resolver := &lazyMCPResolver{tools: []tools.Tool{funcTool{name: "lookup"}}}
	p := activator.NewPlugin([]plugin.Plugin{plugin.New("docs", plugin.WithResolver(resolver))})
	plan, err := p.PlanTurn(t.Context(), plugin.TurnContext{
		Tools: p.Tools(),
		Messages: []*model.Message{{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{Name: activator.DefaultToolName, Parts: []content.Part{
				content.Text{Text: `{"activated":[{"id":"docs"}]}`},
			}},
		}}},
	})
	require.NoError(t, err)
	require.Len(t, plan.Tools, 2)
	assert.Equal(t, "lookup", plan.Tools[1].Spec().Name)
	assert.Empty(t, plan.Anchors.Anchors)
}

func TestSkillDisclosureChecksResolvedToolName(t *testing.T) {
	t.Parallel()
	const localName = "docs.search"
	skill, err := skills.New(skills.Frontmatter{
		Name: "guide", Description: "Read the guide.", AllowedTools: localName,
	}, "Search the docs.", skills.Resources{})
	require.NoError(t, err)
	plugins, err := plugin.CompileWithContext(plugin.CompileContext{
		Features: model.NewFeatures(map[string]bool{plugin.FeatureToolNamespace: true}, plugin.ToolNamespaceFeatureSpec),
	}, []plugin.Plugin{
		plugin.New("docs", plugin.WithResolver(&lazyMCPResolver{tools: []tools.Tool{funcTool{name: localName}}})),
		skills.NewPlugin([]skills.Skill{skill}),
	})
	require.NoError(t, err)
	resolver := plugin.CollectResolver(nil, plugins)
	listed, err := resolver.List(t.Context())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	plan, err := plugin.PlanTurn(t.Context(), plugins, plugin.TurnContext{Tools: listed, Resolver: resolver})
	require.NoError(t, err)
	assert.Empty(t, plan.Tools)
	resolved, err := plan.Resolver.Resolve(t.Context(), listed[0].Spec().Name)
	require.NoError(t, err)
	assert.Nil(t, resolved)
}

func TestActivatorLazyResolverMultiOwnerFeedbackAndNamespaceRepair(t *testing.T) {
	t.Parallel()

	var cpuCalls, logCalls, jiraCalls atomic.Int32
	mcpRes := &lazyMCPResolver{
		tools: []tools.Tool{
			funcTool{
				name: "read_logs",
				desc: "Read service logs",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					logCalls.Add(1)
					return tools.TextResult("logs-ok"), nil
				},
			},
			funcTool{
				name: "get.metric/cpu",
				desc: "Read CPU metric",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					cpuCalls.Add(1)
					return tools.TextResult("cpu=18%"), nil
				},
			},
		},
	}

	mcpPlugin := plugin.New(
		"mcp-ops",
		plugin.WithDisplayName("Ops MCP"),
		plugin.WithDescription("Lazy MCP observability connector"),
		plugin.WithInstruction("Check CPU metrics alongside service logs."),
		plugin.WithResolver(mcpRes),
	)
	jiraPlugin := plugin.New(
		"jira",
		plugin.WithDisplayName("Jira"),
		plugin.WithDescription("Jira issue tracker"),
		plugin.WithTools(funcTool{
			name: "list_issues",
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				jiraCalls.Add(1)
				return tools.TextResult("JIRA-77"), nil
			},
		}),
	)
	linearPlugin := plugin.New(
		"linear",
		plugin.WithDisplayName("Linear"),
		plugin.WithDescription("Linear issue tracker"),
		plugin.WithTools(funcTool{
			name: "list_issues",
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				t.Fatal("linear should remain inactive")
				return nil, nil
			},
		}),
	)

	act := activator.NewPlugin(
		[]plugin.Plugin{mcpPlugin, jiraPlugin, linearPlugin},
		activator.WithAnchorInstructions(true),
	)
	assert.ErrorContains(t, act.Validate(), `claimed by both "jira" and "linear"`)
	assert.Zero(t, mcpRes.listCalls.Load())

	hashedCPUWire := plugin.MangleToolName("mcp-ops", "get.metric/cpu")
	prov := dummyprovider.New(
		dummyprovider.ToolUseResponse("early_ambig", "list_issues", json.RawMessage(`{}`)),
		dummyprovider.ToolUseResponse("act_1", "activate_plugins", json.RawMessage(`{"identifiers":["Ops MCP","JIRA"],"reason":"inspect ops and jira"}`)),
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("c_logs", "read_logs", json.RawMessage(`{}`)),
			dummyprovider.ToolUse("c_cpu", hashedCPUWire, json.RawMessage(`{}`)),
			dummyprovider.ToolUse("c_jira", "jira~~__list_issues", json.RawMessage(`{}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.TextResponse("Ops healthy and JIRA-77 open."),
	)

	recorder := &requestRecorder{}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(prov),
		blades.WithFeatures(map[string]bool{plugin.FeatureToolNamespace: true}),
		blades.WithPlugins(act),
		blades.WithHooks(recorder),
	)
	require.NoError(t, err)
	assert.Zero(t, mcpRes.listCalls.Load())

	outputs, err := runPrompt(context.Background(), agent, "Check ops and issues")
	require.NoError(t, err)

	earlyEnd, ok := findToolEndByID(outputs, "early_ambig")
	require.True(t, ok)
	assert.True(t, earlyEnd.IsError)
	assert.Contains(t, joinTextParts(earlyEnd.Parts), "belongs to inactive plugins (jira, linear)")
	assert.Contains(t, joinTextParts(earlyEnd.Parts), "call activator____activate_plugins")

	assert.Equal(t, int32(1), logCalls.Load())
	assert.Equal(t, int32(1), cpuCalls.Load())
	assert.Equal(t, int32(1), jiraCalls.Load())
	assert.Positive(t, mcpRes.listCalls.Load())

	reqs := recorder.Requests()
	require.Len(t, reqs, 4)
	assert.Contains(t, reqs[0].System, "Use activator____activate_plugins")
	assert.Contains(t, joinTextParts(reqs[0].Messages[0].Parts), "Call activator____activate_plugins")
	assert.Equal(t, []string{"activator____activate_plugins"}, specNames(reqs[0].Tools))
	assert.Equal(t, []string{
		"activator____activate_plugins",
		"jira____list_issues",
		"mcp-ops____read_logs",
		hashedCPUWire,
	}, specNames(reqs[2].Tools))

	baseline2, byMsg2, _ := model.ResolveToolAnchors(reqs[2])
	assert.Equal(t, []string{"activator____activate_plugins"}, specNames(baseline2))
	require.Len(t, byMsg2, 1)
}
