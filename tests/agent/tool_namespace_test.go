package agent_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/skills"
	"github.com/go-kratos/blades/tests/dummyprovider"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentToolNamespaceEliminatesCollisionsAndRepairsCalls(t *testing.T) {
	t.Parallel()

	var ghSearchCalls, notionSearchCalls, jiraCalls, linearCalls atomic.Int32

	ghPlugin := plugin.New(
		"github",
		plugin.WithTools(functionalTool{
			name: "search",
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				ghSearchCalls.Add(1)
				return tools.TextResult("gh-results"), nil
			},
		}),
	)
	notionPlugin := plugin.New(
		"notion",
		plugin.WithTools(functionalTool{
			name: "search",
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				notionSearchCalls.Add(1)
				return tools.TextResult("notion-results"), nil
			},
		}),
	)
	actPlugin := activator.NewPlugin([]plugin.Plugin{
		plugin.New(
			"jira",
			plugin.WithDescription("Jira issues"),
			plugin.WithTools(functionalTool{
				name: "list_issues",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					jiraCalls.Add(1)
					return tools.TextResult("JIRA-101"), nil
				},
			}),
		),
		plugin.New(
			"linear",
			plugin.WithDescription("Linear issues"),
			plugin.WithTools(functionalTool{
				name: "list_issues",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					linearCalls.Add(1)
					return tools.TextResult("LIN-202"), nil
				},
			}),
		),
	})
	pingTool := &countedSkillTool{name: "ping"}

	provider := dummyprovider.New(
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("c_gh", "github____search", json.RawMessage(`{}`)),
			dummyprovider.ToolUse("c_notion", "notion____search", json.RawMessage(`{}`)),
			dummyprovider.ToolUse("c_ambig", "search", json.RawMessage(`{}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.ToolUseResponse("c_act", "activate_plugins", json.RawMessage(`{"identifiers":["jira"],"reason":"fetch jira issues"}`)),
		dummyprovider.ToolUseResponse("c_jira", "jira~~__list_issues", json.RawMessage(`{}`)),
		dummyprovider.TextResponse("All done."),
	)

	gates, err := model.ParseFeatureGates("ToolNamespace=true")
	require.NoError(t, err)

	capture := &skillRequestCapture{}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithTools(pingTool),
		blades.WithPlugins(ghPlugin, notionPlugin, actPlugin),
		blades.WithHooks(capture),
	)
	require.NoError(t, err)

	outputs, err := collectAllAgentOutputs(context.Background(), agent, promptInputs("Search and list"))
	require.NoError(t, err)

	assert.Equal(t, int32(1), ghSearchCalls.Load())
	assert.Equal(t, int32(1), notionSearchCalls.Load())
	assert.Equal(t, int32(1), jiraCalls.Load())
	assert.Zero(t, linearCalls.Load())

	ambigEnd, ok := findToolEnd(outputs, "c_ambig")
	require.True(t, ok)
	assert.True(t, ambigEnd.IsError)
	assert.Contains(t, textFromParts(ambigEnd.Parts), `ambiguous tool name "search"`)

	jiraEnd, ok := findToolEnd(outputs, "c_jira")
	require.True(t, ok)
	assert.False(t, jiraEnd.IsError)
	assert.Equal(t, "JIRA-101", textFromParts(jiraEnd.Parts))

	reqs := capture.Requests()
	require.Len(t, reqs, 4)
	assert.Equal(t, []string{
		"ping",
		"github____search",
		"notion____search",
		"activator____activate_plugins",
	}, toolNames(reqs[0].Tools))

	assert.Equal(t, []string{
		"ping",
		"github____search",
		"notion____search",
		"activator____activate_plugins",
		"jira____list_issues",
	}, toolNames(reqs[2].Tools))

	baseline2, byMsg2, _ := model.ResolveToolAnchors(reqs[2])
	assert.Equal(t, toolNames(reqs[0].Tools), toolNames(baseline2))
	require.Len(t, byMsg2, 1)
}

func TestAgentSkillsAndPluginPolicyWithToolNamespace(t *testing.T) {
	t.Parallel()

	skill, err := skills.New(
		skills.Frontmatter{
			Name:         "code-edit",
			Description:  "Safe workspace editing workflow",
			AllowedTools: "write_file",
		},
		"Load guide.md then call write_file.",
		skills.Resources{References: map[string]string{"guide.md": "always run gofmt"}},
	)
	require.NoError(t, err)

	var writeCalls atomic.Int32
	fsPlugin := plugin.New(
		"fs",
		plugin.WithTools(
			functionalTool{
				name: "read_file",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					return tools.TextResult("file-data"), nil
				},
			},
			functionalTool{
				name: "write_file",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					writeCalls.Add(1)
					return tools.TextResult("written"), nil
				},
			},
			functionalTool{
				name: "rm_rf",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					t.Fatal("rm_rf must be denied by plugin policy")
					return nil, nil
				},
			},
		),
		plugin.WithPolicy(policy.PolicyFunc(func(_ context.Context, req policy.ToolRequest) (policy.Decision, error) {
			if req.Tool.Spec().Name == "rm_rf" {
				return policy.Decision{Action: policy.Deny, Reason: "rm_rf denied"}, nil
			}
			return policy.Decision{Action: policy.Allow}, nil
		})),
	)

	provider := dummyprovider.New(
		dummyprovider.ToolUseResponse("s1", "skills____load_skill", json.RawMessage(`{"name":"code-edit"}`)),
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("r1", "skills____load_skill_resource", json.RawMessage(`{"skill_name":"code-edit","path":"references/guide.md"}`)),
			dummyprovider.ToolUse("w1", "fs____write_file", json.RawMessage(`{"path":"main.go"}`)),
			dummyprovider.ToolUse("d1", "fs____rm_rf", json.RawMessage(`{}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.TextResponse("Edited."),
	)

	capture := &skillRequestCapture{}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(map[string]bool{plugin.FeatureToolNamespace: true}),
		blades.WithPlugins(fsPlugin),
		blades.WithSkills(skill),
		blades.WithHooks(capture),
	)
	require.NoError(t, err)

	outputs, err := collectAllAgentOutputs(context.Background(), agent, promptInputs("Edit main.go"))
	require.NoError(t, err)

	assert.Equal(t, int32(1), writeCalls.Load())
	resEnd, ok := findToolEnd(outputs, "r1")
	require.True(t, ok)
	assert.False(t, resEnd.IsError)
	assert.Contains(t, textFromParts(resEnd.Parts), "always run gofmt")

	denyEnd, ok := findToolEnd(outputs, "d1")
	require.True(t, ok)
	assert.True(t, denyEnd.IsError)
	assert.Contains(t, textFromParts(denyEnd.Parts), "rm_rf denied")

	reqs := capture.Requests()
	require.Len(t, reqs, 3)
	assert.ElementsMatch(t, []string{
		"fs____read_file",
		"fs____rm_rf",
		"skills____list_skills",
		"skills____load_skill",
		"skills____load_skill_resource",
	}, toolNames(reqs[0].Tools))

	assert.Contains(t, toolNames(reqs[1].Tools), "fs____write_file")
	baseline1, byMsg1, _ := model.ResolveToolAnchors(reqs[1])
	assert.NotContains(t, toolNames(baseline1), "fs____write_file")
	require.Len(t, byMsg1, 1)

	extraSkill, err := skills.New(
		skills.Frontmatter{Name: "extra", Description: "Extra skill"},
		"Follow extra rules.",
		skills.Resources{},
	)
	require.NoError(t, err)
	forkedProvider := dummyprovider.New(dummyprovider.TextResponse("Forked ok."))
	forkedCapture := &skillRequestCapture{}
	forked, err := blades.Fork(
		agent,
		blades.WithModel(forkedProvider),
		blades.WithSkills(extraSkill),
		blades.WithHooks(forkedCapture),
	)
	require.NoError(t, err)
	_, err = collectAllAgentOutputs(context.Background(), forked, promptInputs("Hello fork"))
	require.NoError(t, err)
	forkReqs := forkedCapture.Requests()
	require.Len(t, forkReqs, 1)
	assert.Contains(t, forkReqs[0].System, "extra")
	assert.Contains(t, toolNames(forkReqs[0].Tools), "skills____load_skill")
	assert.Contains(t, toolNames(forkReqs[0].Tools), "fs____read_file")
}

func TestAgentRejectsDuplicateToolNamesWithoutNamespace(t *testing.T) {
	t.Parallel()

	provider := dummyprovider.New(dummyprovider.TextResponse("ok"))
	makeSearchTool := func() tools.Tool {
		return functionalTool{
			name: "search",
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				return tools.TextResult("ok"), nil
			},
		}
	}

	t.Run("plugin_vs_plugin", func(t *testing.T) {
		t.Parallel()
		_, err := blades.NewAgent(
			"assistant",
			blades.WithModel(provider),
			blades.WithPlugins(
				plugin.New("github", plugin.WithTools(makeSearchTool())),
				plugin.New("notion", plugin.WithTools(makeSearchTool())),
			),
		)
		require.ErrorContains(t, err, `duplicate tool "search"`)
		require.ErrorContains(t, err, plugin.FeatureToolNamespace)
	})

	t.Run("agent_vs_plugin", func(t *testing.T) {
		t.Parallel()
		_, err := blades.NewAgent(
			"assistant",
			blades.WithModel(provider),
			blades.WithTools(makeSearchTool()),
			blades.WithPlugins(plugin.New("github", plugin.WithTools(makeSearchTool()))),
		)
		require.ErrorContains(t, err, `duplicate tool "search"`)
		require.ErrorContains(t, err, plugin.FeatureToolNamespace)
	})

	t.Run("resolver_vs_plugin", func(t *testing.T) {
		t.Parallel()
		res := &deferredToolResolver{
			visible: []tools.Tool{makeSearchTool()},
		}
		agent, err := blades.NewAgent(
			"assistant",
			blades.WithModel(provider),
			blades.WithToolsResolver(res),
			blades.WithPlugins(plugin.New("github", plugin.WithTools(makeSearchTool()))),
		)
		require.NoError(t, err)
		_, err = agent.Run(t.Context(), promptInputs("hi"))
		require.ErrorContains(t, err, `duplicate tool "search"`)
		require.ErrorContains(t, err, plugin.FeatureToolNamespace)
	})
}
