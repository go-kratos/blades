package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubTool struct {
	name string
}

func (t stubTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: t.name}
}

func (t stubTool) Handle(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
	return tools.TextResult(t.name), nil
}

type mergeablePlugin struct {
	plugin.Base
	items []string
}

func (p mergeablePlugin) Merge(other plugin.Plugin) (plugin.Plugin, error) {
	o, ok := other.(mergeablePlugin)
	if !ok {
		return nil, errors.New("incompatible plugin")
	}
	merged := append([]string(nil), p.items...)
	merged = append(merged, o.items...)
	return mergeablePlugin{Base: p.Base, items: merged}, nil
}

type feedbackResolver struct {
	feedbackMsg string
	tools       map[string]tools.Tool
}

func (r feedbackResolver) List(_ context.Context) ([]tools.Tool, error) {
	var out []tools.Tool
	for _, t := range r.tools {
		out = append(out, t)
	}
	return out, nil
}

func (r feedbackResolver) Resolve(_ context.Context, name string) (tools.Tool, error) {
	if t, ok := r.tools[name]; ok {
		return t, nil
	}
	if r.feedbackMsg != "" {
		return nil, &tools.ErrResolveFeedback{Message: r.feedbackMsg}
	}
	return nil, nil
}

func TestCompileMergesAndValidatesPlugins(t *testing.T) {
	t.Parallel()

	_, err := plugin.Compile([]plugin.Plugin{plugin.New("  ")})
	assert.ErrorIs(t, err, plugin.ErrEmptyPluginName)

	_, err = plugin.Compile([]plugin.Plugin{plugin.New("dup"), plugin.New("dup")})
	assert.ErrorContains(t, err, `duplicate plugin "dup"`)

	_, err = plugin.Compile([]plugin.Plugin{
		plugin.New("bad", plugin.WithValidator(func() error { return errors.New("boom") })),
	})
	assert.ErrorContains(t, err, "boom")

	compiled, err := plugin.Compile([]plugin.Plugin{
		mergeablePlugin{Base: plugin.NewBase("m"), items: []string{"a"}},
		mergeablePlugin{Base: plugin.NewBase("m"), items: []string{"b"}},
	})
	require.NoError(t, err)
	require.Len(t, compiled, 1)
	assert.Equal(t, []string{"a", "b"}, compiled[0].(mergeablePlugin).items)
}

func TestDeclarativePluginAndComposition(t *testing.T) {
	t.Parallel()

	var hookOrder []string
	h1 := recordHook{label: "p1", log: &hookOrder}
	h2 := recordHook{label: "agent", log: &hookOrder}

	p := plugin.New(
		"fs",
		plugin.WithInstruction("Use workspace-relative paths."),
		plugin.WithContextInjector(plugin.FirstUserText("<workspace>/repo</workspace>")),
		plugin.WithTools(
			stubTool{name: "read_file"},
			tools.SerializeBy(stubTool{name: "write_file"}, "path"),
		),
		plugin.WithPolicy(policy.AllowAll()),
		plugin.WithHook(h1),
		plugin.WithTurnPlannerFunc(func(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
			return plugin.TurnPlan{
				Tools:    turn.Tools,
				Resolver: turn.Resolver,
				Anchors: model.ToolAnchors{
					Anchors: []model.ToolAnchor{{AfterToolCallID: "call_1", ToolNames: []string{"write_file"}}},
				},
			}, nil
		}),
	)
	descOnly := plugin.New(
		"linear",
		plugin.WithDescription("Linear connector with 8 tools"),
		plugin.WithContextInjector(plugin.FirstUserText("<linear_org>kratos</linear_org>")),
	)

	xmlSystem, err := plugin.FormatSystemPromptXML(context.Background(), []plugin.Plugin{p, descOnly})
	require.NoError(t, err)
	assert.Equal(t, `<plugins description="The plugins you can use below">
<plugin name="fs">
<plugin.instructions>Use workspace-relative paths.</plugin.instructions>
</plugin>
<plugin name="linear">Linear connector with 8 tools</plugin>
</plugins>`, xmlSystem)

	injected, err := plugin.InjectContext(context.Background(), []plugin.Plugin{p, descOnly}, []*model.Message{
		{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "Fix bug"}}},
	})
	require.NoError(t, err)
	assert.Equal(t, "<workspace>/repo</workspace>\n\n<linear_org>kratos</linear_org>\n\nFix bug", injected[0].Parts[0].(content.Text).Text)

	collectedTools := plugin.CollectTools([]plugin.Plugin{p})
	require.Len(t, collectedTools, 2)
	st, ok := collectedTools[1].(tools.ScheduledTool)
	require.True(t, ok)
	assert.Equal(t, "fs", st.Schedule().Scope)

	hooks := plugin.CollectHooks([]hook.Hook{h2}, []plugin.Plugin{p})
	for _, h := range hooks {
		require.NoError(t, h.BeforeTurn(context.Background(), &hook.Turn{Turn: 1}))
	}
	assert.Equal(t, []string{"p1", "agent"}, hookOrder)

	plan, err := plugin.PlanTurn(context.Background(), []plugin.Plugin{p}, plugin.TurnContext{Tools: collectedTools})
	require.NoError(t, err)
	require.Len(t, plan.Anchors.Anchors, 1)
	assert.Equal(t, "call_1", plan.Anchors.Anchors[0].AfterToolCallID)
}

func TestChainResolversFeedbackFallback(t *testing.T) {
	t.Parallel()

	r1 := feedbackResolver{
		feedbackMsg: "activate first",
		tools:       map[string]tools.Tool{},
	}
	r2 := feedbackResolver{
		tools: map[string]tools.Tool{"real_tool": stubTool{name: "real_tool"}},
	}
	chained := plugin.ChainResolvers(r1, r2)

	found, err := chained.Resolve(context.Background(), "real_tool")
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, "real_tool", found.Spec().Name)

	missing, err := chained.Resolve(context.Background(), "unactivated_tool")
	assert.Nil(t, missing)
	fb, ok := tools.IsResolveFeedback(err)
	require.True(t, ok)
	assert.Equal(t, "activate first", fb.Message)
}

func TestChainedPoliciesRejectMalformedDecisions(t *testing.T) {
	t.Parallel()
	for _, decision := range []policy.Decision{
		{},
		{Action: policy.Modify},
		{Action: policy.Modify, Modified: &policy.ToolRequest{}},
		{Action: policy.Modify, Modified: &policy.ToolRequest{Tool: stubTool{name: "other"}}},
	} {
		p := plugin.ChainPolicies(policy.PolicyFunc(func(context.Context, policy.ToolRequest) (policy.Decision, error) {
			return decision, nil
		}), policy.AllowAll())
		got, err := p.Check(t.Context(), policy.ToolRequest{Tool: stubTool{name: "search"}})
		require.NoError(t, err)
		assert.Equal(t, policy.Deny, got.Action)
		assert.NotEmpty(t, got.Reason)
	}
}

type recordHook struct {
	hook.Noop
	label string
	log   *[]string
}

func (h recordHook) BeforeTurn(_ context.Context, _ *hook.Turn) error {
	*h.log = append(*h.log, h.label)
	return nil
}

func TestContextInjectorSlots(t *testing.T) {
	t.Parallel()

	orig0 := &model.Message{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "turn 1"}}}
	orig1 := &model.Message{Role: model.RoleAssistant, Parts: []content.Part{content.Text{Text: "ack"}}}
	orig2 := &model.Message{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "turn 2"}}}
	orig3 := &model.Message{Role: model.RoleTool, Parts: []content.Part{content.ToolResult{ID: "c1", Name: "t"}}}
	orig := []*model.Message{orig0, orig1, orig2, orig3}

	chain := plugin.ChainContextInjectors(
		plugin.FirstUserText("<first-1>"),
		plugin.FirstUserText("<first-2>"),
		plugin.EveryUserPrompt(func(_ context.Context, _ *model.Message, idx int, isLast bool) ([]content.Part, error) {
			if isLast {
				return []content.Part{content.Text{Text: "<every-last>"}}, nil
			}
			if idx == 0 {
				return []content.Part{content.Text{Text: "<every-0>"}}, nil
			}
			return nil, nil
		}),
		plugin.LastUserText("<last-user>"),
		plugin.TailUserText("<todo>1</todo>"),
		plugin.TailUserText("<plan>ok</plan>"),
	)

	out, err := chain.InjectContext(context.Background(), orig)
	require.NoError(t, err)
	require.Len(t, out, 5)

	assert.Equal(t, "turn 1", orig0.Parts[0].(content.Text).Text)
	assert.Equal(t, "turn 2", orig2.Parts[0].(content.Text).Text)

	assert.Equal(t, "<first-1>\n\n<first-2>\n\nturn 1\n\n<every-0>", out[0].Parts[0].(content.Text).Text)
	assert.Equal(t, "turn 2\n\n<every-last>\n\n<last-user>", out[2].Parts[0].(content.Text).Text)
	assert.Equal(t, model.RoleUser, out[4].Role)
	assert.Equal(t, "<todo>1</todo>\n\n<plan>ok</plan>", out[4].Parts[0].(content.Text).Text)
}

type errorOnMissResolver struct {
	listCalls int
	notFound  error
	tools     map[string]tools.Tool
}

func (r *errorOnMissResolver) List(_ context.Context) ([]tools.Tool, error) {
	r.listCalls++
	var out []tools.Tool
	for _, t := range r.tools {
		out = append(out, t)
	}
	return out, nil
}

func (r *errorOnMissResolver) Resolve(_ context.Context, name string) (tools.Tool, error) {
	if t, ok := r.tools[name]; ok {
		return t, nil
	}
	return nil, r.notFound
}

type countingDynamicResolver struct {
	turnCalls int
	tool      tools.Tool
}

func (r *countingDynamicResolver) List(_ context.Context) ([]tools.Tool, error) {
	return []tools.Tool{r.tool}, nil
}

func (r *countingDynamicResolver) ListTurn(_ context.Context) ([]tools.Tool, error) {
	r.turnCalls++
	return []tools.Tool{r.tool}, nil
}

func (r *countingDynamicResolver) Resolve(_ context.Context, name string) (tools.Tool, error) {
	if r.tool != nil && r.tool.Spec().Name == name {
		return r.tool, nil
	}
	return nil, nil
}

type nilCompilerPlugin struct {
	plugin.Base
}

func (nilCompilerPlugin) Compile(plugin.CompileContext) plugin.Plugin {
	return nil
}

func TestChainResolversContinuesOnNonFeedbackErrors(t *testing.T) {
	t.Parallel()

	mcpRes := &errorOnMissResolver{
		notFound: errors.New("mcp: tool not found"),
		tools:    map[string]tools.Tool{"mcp_tool": stubTool{name: "mcp_tool"}},
	}
	actRes := feedbackResolver{
		feedbackMsg: "call activate_plugins first",
		tools:       map[string]tools.Tool{"plugin_tool": stubTool{name: "plugin_tool"}},
	}
	chained := plugin.ChainResolvers(mcpRes, actRes)

	resolved, err := chained.Resolve(t.Context(), "plugin_tool")
	require.NoError(t, err)
	require.NotNil(t, resolved)
	assert.Equal(t, "plugin_tool", resolved.Spec().Name)

	missing, err := chained.Resolve(t.Context(), "gated_tool")
	assert.Nil(t, missing)
	fb, ok := tools.IsResolveFeedback(err)
	require.True(t, ok)
	assert.Equal(t, "call activate_plugins first", fb.Message)

	onlyMCP := plugin.ChainResolvers(mcpRes, feedbackResolver{tools: map[string]tools.Tool{}})
	missing, err = onlyMCP.Resolve(t.Context(), "unknown")
	assert.Nil(t, missing)
	assert.EqualError(t, err, "mcp: tool not found")
}

func TestCollectResolverCachesStaticListPerRunWhenDynamicPresent(t *testing.T) {
	t.Parallel()

	staticMCP := &errorOnMissResolver{
		notFound: errors.New("not found"),
		tools:    map[string]tools.Tool{"mcp_ping": stubTool{name: "mcp_ping"}},
	}
	dynRes := &countingDynamicResolver{tool: stubTool{name: "dyn_tool"}}

	collected := plugin.CollectResolver(
		staticMCP,
		[]plugin.Plugin{plugin.New("dyn", plugin.WithResolver(dynRes))},
	)
	dynCollected, ok := collected.(tools.DynamicResolver)
	require.True(t, ok)

	initial, err := collected.List(t.Context())
	require.NoError(t, err)
	assert.Len(t, initial, 2)

	for range 3 {
		turnTools, err := dynCollected.ListTurn(t.Context())
		require.NoError(t, err)
		assert.Len(t, turnTools, 2)
	}
	assert.Equal(t, 1, staticMCP.listCalls)
	assert.Equal(t, 3, dynRes.turnCalls)
}

func TestCompileRejectsNilCompilerOutput(t *testing.T) {
	t.Parallel()

	_, err := plugin.Compile([]plugin.Plugin{
		nilCompilerPlugin{Base: plugin.NewBase("bad_compiler")},
	})
	require.ErrorContains(t, err, `plugin "bad_compiler": Compile returned nil`)
}
