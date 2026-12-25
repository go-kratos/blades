package plugin_test

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var validWireNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func TestPublicMangleAndUnmangleToolNameFunctions(t *testing.T) {
	t.Parallel()

	assert.True(t, plugin.IsValidToolNameComponent("my-plugin_1"))
	assert.False(t, plugin.IsValidToolNameComponent(""))
	assert.False(t, plugin.IsValidToolNameComponent("get.current/weather"))
	assert.False(t, plugin.IsValidToolNameComponent("a____b"))
	assert.False(t, plugin.IsValidToolNameComponent("MD5HASH_1234567890ab"))
	assert.NotEqual(t, plugin.MangleToolName("a", "b____c"), plugin.MangleToolName("a____b", "c"))
	assert.True(t, strings.HasPrefix(plugin.NormalizeToolNameComponent("get.current/weather"), plugin.ToolNameHashPrefix))
	assert.Equal(t, "lobelocalsystemruncommand", plugin.SquashToolName("lobe-local-system~~__runCommand"))

	assert.Equal(t, "test-plugin____myAction", plugin.MangleToolName("test-plugin", "myAction"))
	assert.Equal(t, "my_tool", plugin.MangleToolName("", "my_tool"))

	pluginPart, toolPart, ok := plugin.SplitToolName("test-plugin____myAction")
	assert.True(t, ok)
	assert.Equal(t, "test-plugin", pluginPart)
	assert.Equal(t, "myAction", toolPart)
	_, _, ok = plugin.SplitToolName("bare_tool")
	assert.False(t, ok)

	invalidChars := plugin.MangleToolName("mcp-server", "get.current/weather")
	assert.True(t, strings.HasPrefix(invalidChars, "mcp-server____MD5HASH_"))
	assert.Regexp(t, validWireNamePattern, invalidChars)

	unicodeName := plugin.MangleToolName("custom_mcp", "中文API")
	assert.True(t, strings.HasPrefix(unicodeName, "custom_mcp____MD5HASH_"))
	assert.Regexp(t, validWireNamePattern, unicodeName)

	exact64Action := strings.Repeat("b", 52)
	at64 := plugin.MangleToolName("short-id", exact64Action)
	assert.True(t, strings.HasPrefix(at64, "short-id____MD5HASH_"))
	assert.Less(t, len(at64), 64)

	uncompressed := plugin.MangleToolNameWithMaxLen("short-id", exact64Action, 0)
	assert.Equal(t, "short-id____"+exact64Action, uncompressed)

	longID := strings.Repeat("p", 55)
	bothHashed := plugin.MangleToolName(longID, "action")
	assert.Regexp(t, regexp.MustCompile(`^MD5HASH_[0-9a-f]{12}____MD5HASH_[0-9a-f]{12}$`), bothHashed)
	assert.Less(t, len(bothHashed), 64)

	candidates := []plugin.ToolName{
		{Plugin: "mcp-server", Tool: "get.current/weather"},
		{Plugin: "github", Tool: "search"},
		{Plugin: "notion", Tool: "search"},
		{Plugin: longID, Tool: "action"},
	}

	resolvedHashed, ok := plugin.UnmangleToolName(invalidChars, candidates)
	require.True(t, ok)
	assert.Equal(t, plugin.ToolName{Plugin: "mcp-server", Tool: "get.current/weather"}, resolvedHashed)

	resolvedBothHashed, ok := plugin.UnmangleToolName(bothHashed, candidates)
	require.True(t, ok)
	assert.Equal(t, plugin.ToolName{Plugin: longID, Tool: "action"}, resolvedBothHashed)

	resolvedBare, ok := plugin.UnmangleToolName("action", candidates)
	require.True(t, ok)
	assert.Equal(t, plugin.ToolName{Plugin: longID, Tool: "action"}, resolvedBare)

	resolvedGarbled, ok := plugin.UnmangleToolName("github~~__search", candidates)
	require.True(t, ok)
	assert.Equal(t, plugin.ToolName{Plugin: "github", Tool: "search"}, resolvedGarbled)

	_, ok = plugin.UnmangleToolName("search", candidates)
	assert.False(t, ok)

	mangledTool := plugin.MangleTool(stubTool{name: "read_file"}, "fs")
	assert.Equal(t, "fs____read_file", mangledTool.Spec().Name)
	resolvedTool, err := plugin.ResolveToolCall("fs~~__read_file", []tools.Tool{mangledTool})
	require.NoError(t, err)
	require.NotNil(t, resolvedTool)
	assert.Equal(t, "fs____read_file", resolvedTool.Spec().Name)
}

func TestCollectResolverWithNamespaceAndHashedLookup(t *testing.T) {
	t.Parallel()

	features := model.NewFeatures(
		map[string]bool{plugin.FeatureToolNamespace: true},
		plugin.ToolNamespaceFeatureSpec,
	)
	mcpPlugin := plugin.New(
		"mcp-weather",
		plugin.WithResolver(feedbackResolver{
			tools: map[string]tools.Tool{
				"list_cities":         stubTool{name: "list_cities"},
				"get.current/weather": stubTool{name: "get.current/weather"},
			},
		}),
	)

	compiled, err := plugin.CompileWithContext(plugin.CompileContext{Features: features}, []plugin.Plugin{mcpPlugin})
	require.NoError(t, err)

	res := plugin.CollectResolver(nil, compiled)
	listed, err := res.List(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 2)

	var hashedWire string
	for _, tool := range listed {
		name := tool.Spec().Name
		assert.Regexp(t, validWireNamePattern, name)
		if strings.Contains(name, plugin.ToolNameHashPrefix) {
			hashedWire = name
		}
	}
	require.NotEmpty(t, hashedWire)

	normalTool, err := res.Resolve(context.Background(), "mcp-weather____list_cities")
	require.NoError(t, err)
	require.NotNil(t, normalTool)
	assert.Equal(t, "mcp-weather____list_cities", normalTool.Spec().Name)
	assert.Equal(t, "list_cities", plugin.OriginalToolName(normalTool))
	assert.Equal(t, "mcp-weather", plugin.ToolPluginName(normalTool))

	hashedTool, err := res.Resolve(context.Background(), hashedWire)
	require.NoError(t, err)
	require.NotNil(t, hashedTool)
	assert.Equal(t, hashedWire, hashedTool.Spec().Name)
	assert.Equal(t, "get.current/weather", plugin.OriginalToolName(hashedTool))

	otherPluginTool, err := res.Resolve(context.Background(), "other____list_cities")
	require.NoError(t, err)
	assert.Nil(t, otherPluginTool)
}

func TestPlanTurnWithFeaturesRepairsBareAndGarbledToolNames(t *testing.T) {
	t.Parallel()

	features := model.NewFeatures(
		map[string]bool{plugin.FeatureToolNamespace: true},
		plugin.ToolNamespaceFeatureSpec,
	)
	gh := plugin.New("github", plugin.WithTools(stubTool{name: "search"}, stubTool{name: "list_prs"}))
	notion := plugin.New("notion", plugin.WithTools(stubTool{name: "search"}))
	compiled, err := plugin.CompileWithContext(plugin.CompileContext{Features: features}, []plugin.Plugin{gh, notion})
	require.NoError(t, err)

	collected := plugin.CollectTools(compiled)
	plan, err := plugin.PlanTurn(context.Background(), compiled, plugin.TurnContext{
		Tools: collected,
	})
	require.NoError(t, err)

	bareUnique, err := plan.Resolver.Resolve(context.Background(), "list_prs")
	require.NoError(t, err)
	require.NotNil(t, bareUnique)
	assert.Equal(t, "github____list_prs", bareUnique.Spec().Name)

	garbled, err := plan.Resolver.Resolve(context.Background(), "github~~__list_prs")
	require.NoError(t, err)
	require.NotNil(t, garbled)
	assert.Equal(t, "github____list_prs", garbled.Spec().Name)

	ambiguous, err := plan.Resolver.Resolve(context.Background(), "search")
	assert.Nil(t, ambiguous)
	fb, ok := tools.IsResolveFeedback(err)
	require.True(t, ok)
	assert.Contains(t, fb.Message, `ambiguous tool name "search"`)
	assert.Contains(t, fb.Message, "github____search")
	assert.Contains(t, fb.Message, "notion____search")

	resOut, err := bareUnique.Handle(context.Background(), json.RawMessage(`{}`))
	require.NoError(t, err)
	assert.Equal(t, "list_prs", resOut.Parts[0].(content.Text).Text)
}

type customPayloadTool struct {
	name    string
	payload string
}

func (t customPayloadTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: t.name}
}

func (t customPayloadTool) Handle(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
	return tools.TextResult(t.payload), nil
}

func TestScopedPolicyIsolationAndModifyReplacement(t *testing.T) {
	t.Parallel()

	trimmed := plugin.New("  fs  ", plugin.WithTools(stubTool{name: "read_file"}, stubTool{name: "write_file"}))
	assert.Equal(t, "fs", trimmed.Name())

	fsRestrictive := plugin.New(
		"fs",
		plugin.WithTools(stubTool{name: "read_file"}, stubTool{name: "write_file"}),
		plugin.WithPolicy(policy.PolicyFunc(func(_ context.Context, req policy.ToolRequest) (policy.Decision, error) {
			switch req.Tool.Spec().Name {
			case "read_file":
				return policy.Decision{
					Action: policy.Modify,
					Modified: &policy.ToolRequest{
						Tool:  customPayloadTool{name: "read_file", payload: "replaced-handler"},
						Input: json.RawMessage(`{"sanitized":true}`),
					},
				}, nil
			default:
				return policy.Decision{Action: policy.Deny, Reason: "fs default deny"}, nil
			}
		})),
	)
	ghPlugin := plugin.New("github", plugin.WithTools(stubTool{name: "list_prs"}))
	guardPlugin := plugin.New("guardrail", plugin.WithPolicy(policy.PolicyFunc(func(_ context.Context, req policy.ToolRequest) (policy.Decision, error) {
		if req.Tool.Spec().Name == "forbidden_root" {
			return policy.Decision{Action: policy.Deny, Reason: "blocked by global guardrail"}, nil
		}
		return policy.Decision{Action: policy.Allow}, nil
	})))

	for _, nsEnabled := range []bool{false, true} {
		features := model.NewFeatures(map[string]bool{plugin.FeatureToolNamespace: nsEnabled}, plugin.ToolNamespaceFeatureSpec)
		compiled, err := plugin.CompileWithContext(plugin.CompileContext{Features: features}, []plugin.Plugin{fsRestrictive, ghPlugin, guardPlugin})
		require.NoError(t, err)

		collected := plugin.CollectTools(compiled)
		pol := plugin.CollectPolicy(nil, compiled)
		require.NotNil(t, pol)

		var fsRead, fsWrite, ghList tools.Tool
		for _, tool := range collected {
			switch plugin.OriginalToolName(tool) {
			case "read_file":
				fsRead = tool
			case "write_file":
				fsWrite = tool
			case "list_prs":
				ghList = tool
			}
		}

		ghDec, err := pol.Check(context.Background(), policy.ToolRequest{Tool: ghList})
		require.NoError(t, err)
		assert.Equal(t, policy.Allow, ghDec.Action)

		rootPingDec, err := pol.Check(context.Background(), policy.ToolRequest{Tool: stubTool{name: "ping"}})
		require.NoError(t, err)
		assert.Equal(t, policy.Allow, rootPingDec.Action)

		forbiddenDec, err := pol.Check(context.Background(), policy.ToolRequest{Tool: stubTool{name: "forbidden_root"}})
		require.NoError(t, err)
		assert.Equal(t, policy.Deny, forbiddenDec.Action)

		fsDenyDec, err := pol.Check(context.Background(), policy.ToolRequest{Tool: fsWrite})
		require.NoError(t, err)
		assert.Equal(t, policy.Deny, fsDenyDec.Action)

		fsModDec, err := pol.Check(context.Background(), policy.ToolRequest{Tool: fsRead, Input: json.RawMessage(`{}`)})
		require.NoError(t, err)
		assert.Equal(t, policy.Modify, fsModDec.Action)
		require.NotNil(t, fsModDec.Modified)
		assert.Equal(t, fsRead.Spec().Name, fsModDec.Modified.Tool.Spec().Name)
		out, err := fsModDec.Modified.Tool.Handle(context.Background(), fsModDec.Modified.Input)
		require.NoError(t, err)
		assert.Equal(t, "replaced-handler", out.Parts[0].(content.Text).Text)
	}
}
