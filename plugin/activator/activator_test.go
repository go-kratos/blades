package activator_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dummyTool struct {
	name string
	desc string
}

func (t dummyTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: t.name, Description: t.desc}
}

func (t dummyTool) Handle(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
	return tools.TextResult("ok:" + t.name), nil
}

func TestActivatorValidationAndXMLCatalog(t *testing.T) {
	t.Parallel()

	assert.ErrorContains(t, activator.NewPlugin([]plugin.Plugin{plugin.New("")}).Validate(), "target plugin name must not be empty")
	assert.ErrorContains(t, activator.NewPlugin([]plugin.Plugin{plugin.New("gh", plugin.WithTools(dummyTool{name: "gh_1"}))}, activator.WithName("  ")).Validate(), "plugin name must not be empty")
	assert.ErrorContains(t, activator.NewPlugin([]plugin.Plugin{plugin.New("gh", plugin.WithTools(dummyTool{name: "gh_1"}))}, activator.WithToolName("")).Validate(), "tool name must not be empty")
	for _, target := range []plugin.Plugin{
		plugin.New("empty"),
		plugin.New("description", plugin.WithDescription("Catalog text only")),
		plugin.New("blank", plugin.WithInstruction(" \n\t ")),
	} {
		assert.ErrorContains(t, activator.NewPlugin([]plugin.Plugin{target}).Validate(), "must provide instructions, a tool, or a resolver")
	}
	assert.ErrorContains(t, activator.NewPlugin([]plugin.Plugin{
		plugin.New("Foo", plugin.WithTools(dummyTool{name: "foo_1"})),
		plugin.New("foo", plugin.WithTools(dummyTool{name: "foo_2"})),
	}).Validate(), `duplicate plugin "foo" (conflicts with "Foo")`)
	assert.ErrorContains(t, activator.NewPlugin([]plugin.Plugin{
		plugin.New("a", plugin.WithTools(dummyTool{name: "shared"})),
		plugin.New("b", plugin.WithTools(dummyTool{name: "shared"})),
	}).Validate(), `claimed by both "a" and "b"`)

	p := activator.NewPlugin([]plugin.Plugin{
		plugin.New(
			"github",
			plugin.WithDisplayName("GitHub <Cloud>"),
			plugin.WithDescription(`User's "PRs" & Issues`),
			plugin.WithTools(dummyTool{name: "gh_pr_list"}),
		),
	})
	require.NoError(t, p.Validate())

	sysParts, err := p.Prompt().Build(context.Background())
	require.NoError(t, err)
	sysText, err := prompt.JoinText(sysParts)
	require.NoError(t, err)
	assert.Contains(t, sysText, "Use activate_plugins to enable relevant plugins")
	assert.NotContains(t, sysText, `<available_plugins description=`)
	system, err := plugin.FormatSystemPromptXML(t.Context(), []plugin.Plugin{p})
	require.NoError(t, err)
	require.NoError(t, xml.Unmarshal([]byte(system), &struct{}{}))

	injected, err := p.ContextInjector().InjectContext(context.Background(), []*model.Message{
		{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "hello"}}},
	})
	require.NoError(t, err)
	userText := injected[0].Parts[0].(content.Text).Text
	assert.Contains(t, userText, `<available_plugins`)
	assert.Contains(t, userText, `identifier="github" name="GitHub &lt;Cloud&gt;">User's "PRs" &amp; Issues</plugin>`)
	assert.NotContains(t, userText, "&#39;")
	assert.NotContains(t, userText, "&#34;")
}

func TestActivatorPromptOnlyReplay(t *testing.T) {
	t.Parallel()

	p := activator.New([]plugin.Plugin{
		plugin.New("reports", plugin.WithPrompt(prompt.Text("Lead with the finding."))),
	})
	require.NoError(t, p.Validate())
	args := json.RawMessage(`{"identifiers":["reports"],"reason":"Write a report"}`)
	activate := func(messages []*model.Message) *tools.Result {
		t.Helper()
		plan, err := p.PlanTurn(t.Context(), plugin.TurnContext{Tools: p.Tools(), Messages: messages})
		require.NoError(t, err)
		require.Len(t, plan.Tools, 1)
		require.Equal(t, activator.DefaultToolName, plan.Tools[0].Spec().Name)
		assert.Empty(t, plan.Anchors.Anchors)
		res, err := plan.Tools[0].Handle(t.Context(), args)
		require.NoError(t, err)
		return res
	}

	first := activate(nil)
	const expected = `{"activated":[{"id":"reports","name":"reports","tools":[],"instructions":"Lead with the finding."}]}`
	assert.JSONEq(t, expected, first.Parts[0].(content.Text).Text)
	history := []*model.Message{
		{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "act", Name: activator.DefaultToolName, Parts: first.Parts},
		}},
	}
	assert.JSONEq(t, `{"activated":[],"already_active":["reports"]}`, activate(history).Parts[0].(content.Text).Text)
	// Compaction removed the activation result.
	assert.JSONEq(t, expected, activate(nil).Parts[0].(content.Text).Text)
}

func TestActivatorSmartResolutionAndTurnPlan(t *testing.T) {
	t.Parallel()

	ghList := dummyTool{name: "gh_pr_list", desc: "List PRs"}
	linearCreate := dummyTool{name: "linear_issue_create", desc: "Create issue"}

	p := activator.New(
		[]plugin.Plugin{
			plugin.New(
				"github",
				plugin.WithDisplayName("GitHub"),
				plugin.WithDescription("GitHub connector"),
				plugin.WithInstruction("Always pass owner/repo."),
				plugin.WithTools(ghList),
			),
			plugin.New(
				"linear",
				plugin.WithDisplayName("Linear"),
				plugin.WithDescription("Linear connector"),
				plugin.WithTools(linearCreate),
			),
		},
		activator.WithAnchorInstructions(true),
	)
	require.NoError(t, p.Validate())

	initialTools := p.Tools()
	plan0, err := p.PlanTurn(context.Background(), plugin.TurnContext{Tools: initialTools})
	require.NoError(t, err)
	require.Len(t, plan0.Tools, 1)
	assert.Equal(t, activator.ToolActivatePluginsName, plan0.Tools[0].Spec().Name)

	resolved, err := plan0.Resolver.Resolve(context.Background(), "gh_pr_list")
	assert.Nil(t, resolved)
	fb, ok := tools.IsResolveFeedback(err)
	require.True(t, ok)
	assert.Contains(t, fb.Message, `call activate_plugins with identifier "github" first`)

	res, err := plan0.Tools[0].Handle(
		context.Background(),
		json.RawMessage(`{"identifiers":["GITHUB","linear_issue_create","nonexistent"],"reason":"Manage PR and issue"}`),
	)
	require.NoError(t, err)

	msgs := []*model.Message{
		{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "act_1", Name: activator.ToolActivatePluginsName, Input: json.RawMessage(`{"identifiers":["GITHUB","linear_issue_create"],"reason":"test"}`)},
		}},
		{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "act_1", Name: activator.ToolActivatePluginsName, Parts: res.Parts},
		}},
	}

	plan1, err := p.PlanTurn(context.Background(), plugin.TurnContext{
		Messages: msgs,
		Tools:    initialTools,
	})
	require.NoError(t, err)
	assert.Len(t, plan1.Tools, 3)
	require.Len(t, plan1.Anchors.Anchors, 1)
	assert.Equal(t, "act_1", plan1.Anchors.Anchors[0].AfterToolCallID)
	assert.Equal(t, []string{"gh_pr_list", "linear_issue_create"}, plan1.Anchors.Anchors[0].ToolNames)
	assert.Equal(t, "Always pass owner/repo.", plan1.Anchors.Anchors[0].Instructions)

	res2, err := plan1.Tools[0].Handle(
		context.Background(),
		json.RawMessage(`{"identifiers":["github"],"reason":"again"}`),
	)
	require.NoError(t, err)
	assert.Contains(t, res2.Parts[0].(content.Text).Text, `"already_active":["github"]`)
}

func TestActivatorPluginsFromToolsAndMerge(t *testing.T) {
	t.Parallel()

	const compileTimeCheck = activator.DefaultSystemInstruction
	assert.NotEmpty(t, compileTimeCheck)

	p1 := activator.NewPlugin(activator.PluginsFromTools(dummyTool{name: "t1", desc: "Tool 1"}))
	p2 := activator.NewPlugin(
		activator.PluginsFromTools(dummyTool{name: "t2", desc: "Tool 2"}),
		activator.WithSystemInstruction("Custom merged activator prompt."),
		activator.WithAnchorInstructions(true),
	)
	merged, err := p1.Merge(p2)
	require.NoError(t, err)

	mp := merged.(*activator.Plugin)
	require.NoError(t, mp.Validate())
	assert.Len(t, mp.Tools(), 3)
	parts, err := mp.Prompt().Build(context.Background())
	require.NoError(t, err)
	promptText, err := prompt.JoinText(parts)
	require.NoError(t, err)
	assert.Equal(t, "Custom merged activator prompt.", promptText)

	pConflict := activator.NewPlugin(
		activator.PluginsFromTools(dummyTool{name: "t3", desc: "Tool 3"}),
		activator.WithSystemInstruction("Different custom prompt."),
	)
	_, err = mp.Merge(pConflict)
	assert.ErrorContains(t, err, "conflicting system instructions")
}

func TestActivatorCustomPluginAndToolNames(t *testing.T) {
	t.Parallel()

	p := activator.New(
		[]plugin.Plugin{
			plugin.New(
				"mcp-github",
				plugin.WithDescription("GitHub MCP connector"),
				plugin.WithTools(dummyTool{name: "gh_search"}),
			),
		},
		activator.WithName("mcp-activator"),
		activator.WithToolName("activatePlugins"),
	)
	require.NoError(t, p.Validate())
	assert.Equal(t, "mcp-activator", p.Name())
	assert.Equal(t, "activatePlugins", p.ToolName())

	sysParts, err := p.Prompt().Build(context.Background())
	require.NoError(t, err)
	sysText, err := prompt.JoinText(sysParts)
	require.NoError(t, err)
	assert.Contains(t, sysText, "Use activatePlugins to enable relevant plugins")

	injected, err := p.ContextInjector().InjectContext(context.Background(), []*model.Message{
		{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "hello"}}},
	})
	require.NoError(t, err)
	assert.Contains(t, injected[0].Parts[0].(content.Text).Text, "Call activatePlugins to enable them when needed.")

	plan, err := p.PlanTurn(context.Background(), plugin.TurnContext{Tools: p.Tools()})
	require.NoError(t, err)
	require.Len(t, plan.Tools, 1)
	assert.Equal(t, "activatePlugins", plan.Tools[0].Spec().Name)

	_, err = plan.Resolver.Resolve(context.Background(), "gh_search")
	fb, ok := tools.IsResolveFeedback(err)
	require.True(t, ok)
	assert.Contains(t, fb.Message, `call activatePlugins with identifier "mcp-github" first`)
}

func TestActivatorAmbiguousDisplayNameDoesNotGuess(t *testing.T) {
	t.Parallel()

	p := activator.NewPlugin([]plugin.Plugin{
		plugin.New("gh-public", plugin.WithDisplayName("GitHub"), plugin.WithTools(dummyTool{name: "gh_pub_list"})),
		plugin.New("gh-enterprise", plugin.WithDisplayName("github"), plugin.WithTools(dummyTool{name: "gh_ent_list"})),
		plugin.New("lin", plugin.WithDisplayName("Linear Cloud"), plugin.WithTools(dummyTool{name: "lin_list"})),
	})
	require.NoError(t, p.Validate())

	plan, err := p.PlanTurn(context.Background(), plugin.TurnContext{Tools: p.Tools()})
	require.NoError(t, err)

	res, err := plan.Tools[0].Handle(
		context.Background(),
		json.RawMessage(`{"identifiers":["GitHub","GH-PUBLIC","linear cloud"],"reason":"check resolution"}`),
	)
	require.NoError(t, err)
	text := res.Parts[0].(content.Text).Text
	assert.Contains(t, text, `"not_found":["GitHub"]`)
	assert.Contains(t, text, `"id":"gh-public"`)
	assert.Contains(t, text, `"id":"lin"`)
	assert.NotContains(t, text, `"id":"gh-enterprise"`)
}

func TestActivatorResumesWhenTargetToolListEvolves(t *testing.T) {
	t.Parallel()

	p := activator.NewPlugin([]plugin.Plugin{
		plugin.New(
			"github",
			plugin.WithDisplayName("GitHub"),
			plugin.WithTools(
				dummyTool{name: "gh_pr_list"},
				dummyTool{name: "gh_pr_merge"},
			),
		),
	})
	require.NoError(t, p.Validate())

	carriedHistory := []*model.Message{
		{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "act_old", Name: activator.ToolActivatePluginsName, Input: json.RawMessage(`{"identifiers":["github"],"reason":"resume"}`)},
		}},
		{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{
				ID:   "act_old",
				Name: activator.ToolActivatePluginsName,
				Parts: []content.Part{
					content.Text{Text: `{"activated":[{"id":"github","name":"GitHub","tools":["gh_pr_list"]}]}`},
				},
			},
		}},
	}

	plan, err := p.PlanTurn(context.Background(), plugin.TurnContext{
		Messages: carriedHistory,
		Tools:    p.Tools(),
	})
	require.NoError(t, err)
	require.Len(t, plan.Tools, 3)
	require.Len(t, plan.Anchors.Anchors, 1)
	assert.Equal(t, "act_old", plan.Anchors.Anchors[0].AfterToolCallID)
	assert.Equal(t, []string{"gh_pr_list", "gh_pr_merge"}, plan.Anchors.Anchors[0].ToolNames)
}
