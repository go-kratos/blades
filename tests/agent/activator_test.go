package agent_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/compact"
	"github.com/go-kratos/blades/content"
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
)

func TestAgentActivatorOnDemandFlowAndInlineAnchors(t *testing.T) {
	t.Parallel()

	var ghCalls, slackCalls atomic.Int32
	ghListPRs := functionalTool{
		name: "github_list_prs",
		fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
			ghCalls.Add(1)
			return tools.TextResult("[#268] inline tool anchoring"), nil
		},
	}
	slackPost := functionalTool{
		name: "slack_post_message",
		fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
			slackCalls.Add(1)
			return tools.TextResult("sent"), nil
		},
	}
	baselinePing := &countedSkillTool{name: "ping"}

	actPlugin := activator.NewPlugin([]activator.Entry{
		{
			ID:           "github",
			Name:         "GitHub",
			Description:  "GitHub repository, PR, and issue operations",
			Instructions: "Always target go-kratos/blades unless told otherwise.",
			Tools:        []tools.Tool{ghListPRs},
		},
		{
			ID:          "slack",
			Name:        "Slack",
			Description: "Post notifications to Slack channels",
			Tools:       []tools.Tool{slackPost},
		},
	})

	// Turn 1: LLM prematurely calls github_list_prs without activating -> receives ErrResolveFeedback!
	// Turn 2: LLM calls activate_tools(["github"]) -> unlocks github_list_prs!
	// Turn 3: LLM calls github_list_prs -> succeeds!
	// Turn 4: LLM replies to user.
	provider := dummyprovider.New(
		dummyprovider.ToolUseResponse("early_1", "github_list_prs", json.RawMessage(`{}`)),
		dummyprovider.ToolUseResponse("act_1", activator.ToolActivateToolsName, json.RawMessage(`{"identifiers":["github"],"reason":"List open PRs"}`)),
		dummyprovider.ToolUseResponse("gh_1", "github_list_prs", json.RawMessage(`{}`)),
		dummyprovider.TextResponse("Open PR: #268."),
	)
	capture := &skillRequestCapture{}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithTools(baselinePing),
		blades.WithPlugins(actPlugin),
		blades.WithHooks(capture),
	)
	require.NoError(t, err)

	outputs, err := collectAllAgentOutputs(context.Background(), agent, promptInputs("List open PRs"))
	require.NoError(t, err)

	// Early call was blocked with actionable ErrResolveFeedback, then succeeded after activate_tools.
	earlyEnd, found := findToolEnd(outputs, "early_1")
	require.True(t, found)
	assert.True(t, earlyEnd.IsError)
	assert.Contains(t, textFromParts(earlyEnd.Parts), `call activate_tools with identifier "github" first`)
	assert.Equal(t, int32(1), ghCalls.Load())
	assert.Zero(t, slackCalls.Load())

	reqs := capture.Requests()
	require.Len(t, reqs, 4)

	// System prompt wraps plugin instructions in <tools><tool name="activator"><tool.instructions>...
	// while <available_tools> is prepended to the first user message (leaving System shared & stable!).
	assert.Contains(t, reqs[0].System, `<tools description="The tools you can use below">`)
	assert.Contains(t, reqs[0].System, `<tool name="activator">`)
	assert.Contains(t, reqs[0].System, `<tool.instructions>`)
	assert.NotContains(t, reqs[0].System, `<available_tools description=`)
	assert.Equal(t, reqs[0].System, reqs[1].System)
	assert.Equal(t, reqs[1].System, reqs[2].System)
	assert.Equal(t, reqs[2].System, reqs[3].System)

	firstUser0 := textFromParts(reqs[0].Messages[0].Parts)
	assert.Contains(t, firstUser0, `<available_tools description="These tools are available on demand`)
	assert.Contains(t, firstUser0, "</available_tools>\n\nList open PRs")
	assert.Equal(t, firstUser0, textFromParts(reqs[1].Messages[0].Parts))
	assert.Equal(t, firstUser0, textFromParts(reqs[2].Messages[0].Parts))
	assert.Equal(t, firstUser0, textFromParts(reqs[3].Messages[0].Parts))

	// Before activation: only baselinePing + activate_tools are in Request.Tools.
	assert.Equal(t, []string{"ping", activator.ToolActivateToolsName}, toolNames(reqs[0].Tools))
	assert.Equal(t, []string{"ping", activator.ToolActivateToolsName}, toolNames(reqs[1].Tools))

	// After activation: Request.Tools contains github_list_prs (still not slack_post_message),
	// AND ResolveToolAnchors keeps baseline tools[] identical to Turn 1 while anchoring github_list_prs at act_1!
	assert.Equal(t, []string{"ping", activator.ToolActivateToolsName, "github_list_prs"}, toolNames(reqs[2].Tools))
	baseline2, byMsg2, _ := model.ResolveToolAnchors(reqs[2])
	assert.Equal(t, []string{"ping", activator.ToolActivateToolsName}, toolNames(baseline2))
	require.Len(t, byMsg2, 1)
}

func TestAgentActivatorRejectsSameWaveCallAndWrapsWholePlugin(t *testing.T) {
	t.Parallel()

	var (
		writeCalls atomic.Int32
		hookSawEnd atomic.Bool
	)
	wrappedPlugin := plugin.New(
		"workspace-fs",
		plugin.WithInstruction("Stay inside workspace root."),
		plugin.WithTools(
			tools.SerializeBy(functionalTool{
				name: "fs_write",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					writeCalls.Add(1)
					return tools.TextResult("written"), nil
				},
			}, "path"),
			functionalTool{
				name: "fs_rm_root",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					t.Fatal("fs_rm_root must be blocked by wrapped plugin policy")
					return nil, nil
				},
			},
		),
		plugin.WithPolicy(policy.PolicyFunc(func(_ context.Context, req policy.ToolRequest) (policy.Decision, error) {
			if req.Tool.Spec().Name == "fs_rm_root" {
				return policy.Decision{Action: policy.Deny, Reason: "rm root forbidden"}, nil
			}
			return policy.Decision{Action: policy.Allow}, nil
		})),
		plugin.WithHook(&afterToolFlagHook{ran: &hookSawEnd}),
	)

	actPlugin := activator.NewPlugin([]activator.Entry{
		activator.EntryFromPlugin(wrappedPlugin, "Workspace file read/write tools"),
	})

	// Wave 1 tries to call activate_tools AND fs_write in the SAME parallel wave -> fs_write rejected!
	// Wave 2 calls fs_write (allowed) and fs_rm_root (denied by wrappedPlugin's policy!).
	provider := dummyprovider.New(
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("act_1", activator.ToolActivateToolsName, json.RawMessage(`{"identifiers":["workspace-fs"],"reason":"edit files"}`)),
			dummyprovider.ToolUse("same_wave_write", "fs_write", json.RawMessage(`{"path":"a.txt"}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("next_wave_write", "fs_write", json.RawMessage(`{"path":"a.txt"}`)),
			dummyprovider.ToolUse("next_wave_rm", "fs_rm_root", json.RawMessage(`{}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.TextResponse("Completed."),
	)

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithPlugins(actPlugin),
	)
	require.NoError(t, err)

	outputs, err := collectAllAgentOutputs(context.Background(), agent, promptInputs("Write file"))
	require.NoError(t, err)

	sameWaveEnd, ok := findToolEnd(outputs, "same_wave_write")
	require.True(t, ok)
	assert.True(t, sameWaveEnd.IsError)
	assert.Contains(t, textFromParts(sameWaveEnd.Parts), "not active yet")

	nextWriteEnd, ok := findToolEnd(outputs, "next_wave_write")
	require.True(t, ok)
	assert.False(t, nextWriteEnd.IsError)
	assert.Equal(t, int32(1), writeCalls.Load())

	rmEnd, ok := findToolEnd(outputs, "next_wave_rm")
	require.True(t, ok)
	assert.True(t, rmEnd.IsError)
	assert.Contains(t, textFromParts(rmEnd.Parts), "rm root forbidden")
	assert.True(t, hookSawEnd.Load())
}

func TestAgentSkillsAndActivatorComposeAndRespectCompaction(t *testing.T) {
	t.Parallel()

	skill, err := skills.New(
		skills.Frontmatter{
			Name:         "sql-review",
			Description:  "SQL review rules",
			AllowedTools: "sql_explain",
		},
		"Run sql_explain before approving migrations.",
		skills.Resources{},
	)
	require.NoError(t, err)

	sqlExplain := &countedSkillTool{name: "sql_explain"}
	ghComment := &countedSkillTool{name: "gh_comment_pr"}

	actPlugin := activator.NewPlugin([]activator.Entry{
		{
			ID:          "github",
			Description: "Comment on GitHub PRs",
			Tools:       []tools.Tool{ghComment},
		},
	})

	// Pre-populate session with an old activate_tools result that compaction will drop,
	// followed by a recent load_skill result that survives compaction.
	oldActJSON := `{"activated":[{"id":"github","name":"github","tools":["gh_comment_pr"]}]}`
	recentSkillJSON := `{"frontmatter":{"name":"sql-review","description":"SQL review rules","allowed-tools":"sql_explain"},"instructions":"Run sql_explain before approving migrations.","resources":{"assets":[],"references":[],"scripts":[]},"skill_name":"sql-review"}`

	sess := session.NewSession(session.WithMessages(
		&model.Message{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "act_old", Name: activator.ToolActivateToolsName, Input: json.RawMessage(`{"identifiers":["github"],"reason":"old"}`)},
		}},
		&model.Message{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "act_old", Name: activator.ToolActivateToolsName, Parts: []content.Part{content.Text{Text: oldActJSON}}},
		}},
		&model.Message{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "skill_keep", Name: skills.ToolLoadSkillName, Input: json.RawMessage(`{"name":"sql-review"}`)},
		}},
		&model.Message{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "skill_keep", Name: skills.ToolLoadSkillName, Parts: []content.Part{content.Text{Text: recentSkillJSON}}},
		}},
	))

	provider := dummyprovider.New(dummyprovider.TextResponse("Reviewed."))
	capture := &skillRequestCapture{}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithTools(sqlExplain),
		blades.WithSkills(skill),
		blades.WithPlugins(actPlugin),
		blades.WithHooks(capture),
		// Drop the first two messages (act_old), keeping skill_keep!
		blades.WithCompact(compact.CompactorFunc(func(_ context.Context, req compact.Request) ([]*model.Message, error) {
			return req.Messages[2:], nil
		})),
		blades.WithContextWindow(model.ContextWindow{MaxTokens: 14_000}),
		blades.WithTokenCounter(model.TokenCounterFunc(func(context.Context, *model.Request) (model.TokenCount, error) {
			return model.TokenCount{Input: 10_000}, nil
		})),
	)
	require.NoError(t, err)

	ctx := session.NewContext(context.Background(), sess)
	_, err = collectAllAgentOutputs(ctx, agent, promptInputs("Check migration"))
	require.NoError(t, err)

	reqs := capture.Requests()
	require.Len(t, reqs, 1)
	// Compacted act_old is revoked (gh_comment_pr hidden), while surviving skill_keep unlocks sql_explain and anchors it!
	assert.Contains(t, toolNames(reqs[0].Tools), "sql_explain")
	assert.NotContains(t, toolNames(reqs[0].Tools), "gh_comment_pr")
	baseline, byMsg, _ := model.ResolveToolAnchors(reqs[0])
	assert.NotContains(t, toolNames(baseline), "sql_explain")
	require.Len(t, byMsg, 1)
}
