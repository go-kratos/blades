package agent_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/tests/dummyprovider"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type functionalTool struct {
	name string
	fn   func(ctx context.Context, input json.RawMessage) (*tools.Result, error)
}

func (t functionalTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: t.name, Description: t.name}
}

func (t functionalTool) Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	return t.fn(ctx, input)
}

func TestAgentPluginBundlesPromptToolsPolicyAndHooks(t *testing.T) {
	t.Parallel()

	var afterToolRan atomic.Bool
	pluginHook := &afterToolFlagHook{ran: &afterToolRan}

	allowReadOnly := policy.PolicyFunc(func(_ context.Context, req policy.ToolRequest) (policy.Decision, error) {
		if req.Tool.Spec().Name == "drop_table" {
			return policy.Decision{Action: policy.Deny, Reason: "drop_table disabled by db plugin"}, nil
		}
		return policy.Decision{Action: policy.Allow}, nil
	})

	dbPlugin := plugin.New(
		"database",
		plugin.WithInstruction("Always prefer parameterized SQL."),
		plugin.WithTools(
			functionalTool{
				name: "run_sql",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					return tools.TextResult("rows=3"), nil
				},
			},
			functionalTool{
				name: "drop_table",
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					t.Fatal("drop_table must be blocked by plugin policy")
					return nil, nil
				},
			},
		),
		plugin.WithPolicy(allowReadOnly),
		plugin.WithHook(pluginHook),
	)

	provider := dummyprovider.New(
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("c1", "run_sql", json.RawMessage(`{"q":"SELECT 1"}`)),
			dummyprovider.ToolUse("c2", "drop_table", json.RawMessage(`{"table":"users"}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.TextResponse("Done."),
	)
	capture := &skillRequestCapture{}
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithInstruction("You are an analyst."),
		blades.WithPlugins(dbPlugin),
		blades.WithHooks(capture),
	)
	require.NoError(t, err)

	outputs, err := collectAllAgentOutputs(context.Background(), agent, promptInputs("Query and drop"))
	require.NoError(t, err)
	assert.True(t, afterToolRan.Load())

	reqs := capture.Requests()
	require.Len(t, reqs, 2)
	assert.Contains(t, reqs[0].System, "You are an analyst.")
	assert.Contains(t, reqs[0].System, `<tools description="The tools you can use below">`)
	assert.Contains(t, reqs[0].System, "<tool name=\"database\">\n<tool.instructions>Always prefer parameterized SQL.</tool.instructions>\n</tool>")
	assert.ElementsMatch(t, []string{"run_sql", "drop_table"}, toolNames(reqs[0].Tools))

	end1, ok := findToolEnd(outputs, "c1")
	require.True(t, ok)
	assert.False(t, end1.IsError)
	assert.Equal(t, "rows=3", textFromParts(end1.Parts))

	end2, ok := findToolEnd(outputs, "c2")
	require.True(t, ok)
	assert.True(t, end2.IsError)
	assert.Contains(t, textFromParts(end2.Parts), "drop_table disabled by db plugin")
}

func TestAgentToolWaveLaneSchedulingOrderedAndSerializeBy(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		pathAOrder     []string
		orderedLog     []string
		activeOnPathA  atomic.Int32
		overlapFailure atomic.Bool
	)
	// pathBStarted and pathACanFinish prove /b.txt runs concurrently with /a.txt!
	pathBStarted := make(chan struct{})
	var closeOnce sync.Once

	writeFile := tools.SerializeBy(functionalTool{
		name: "write_file",
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			filePath := gjson.GetBytes(input, "path").String()
			switch filePath {
			case "/a.txt":
				if activeOnPathA.Add(1) > 1 {
					overlapFailure.Store(true)
				}
				// Wait until /b.txt has entered Handle concurrently!
				select {
				case <-pathBStarted:
				case <-time.After(2 * time.Second):
					overlapFailure.Store(true)
				}
				mu.Lock()
				pathAOrder = append(pathAOrder, "write:/a.txt")
				mu.Unlock()
				activeOnPathA.Add(-1)
			case "/b.txt":
				closeOnce.Do(func() { close(pathBStarted) })
			}
			return tools.TextResult("wrote " + filePath), nil
		},
	}, "path")

	editFile := tools.SerializeBy(functionalTool{
		name: "edit_file",
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			filePath := gjson.GetBytes(input, "path").String()
			if filePath == "/a.txt" {
				if activeOnPathA.Add(1) > 1 {
					overlapFailure.Store(true)
				}
				mu.Lock()
				pathAOrder = append(pathAOrder, "edit:/a.txt")
				mu.Unlock()
				activeOnPathA.Add(-1)
			}
			return tools.TextResult("edited " + filePath), nil
		},
	}, "path")

	postMsg := tools.Ordered(functionalTool{
		name: "post_message",
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			seq := gjson.GetBytes(input, "seq").String()
			if seq == "1" {
				time.Sleep(15 * time.Millisecond)
			}
			mu.Lock()
			orderedLog = append(orderedLog, seq)
			mu.Unlock()
			return tools.TextResult("posted " + seq), nil
		},
	})

	fsPlugin := plugin.New("fs", plugin.WithTools(writeFile, editFile))
	chatPlugin := plugin.New("chat", plugin.WithTools(postMsg))

	provider := dummyprovider.New(
		dummyprovider.AssistantResponse([]content.Part{
			dummyprovider.ToolUse("w1", "write_file", json.RawMessage(`{"path":"/a.txt"}`)),
			dummyprovider.ToolUse("e1", "edit_file", json.RawMessage(`{"path":"/a.txt"}`)),
			dummyprovider.ToolUse("w2", "write_file", json.RawMessage(`{"path":"/b.txt"}`)),
			dummyprovider.ToolUse("m1", "post_message", json.RawMessage(`{"seq":"1"}`)),
			dummyprovider.ToolUse("m2", "post_message", json.RawMessage(`{"seq":"2"}`)),
			dummyprovider.ToolUse("m3", "post_message", json.RawMessage(`{"seq":"3"}`)),
		}, dummyprovider.WithStopReason(model.StopToolUse)),
		dummyprovider.TextResponse("All tools finished cleanly."),
	)

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithPlugins(fsPlugin, chatPlugin),
	)
	require.NoError(t, err)

	_, err = collectAllAgentOutputs(context.Background(), agent, promptInputs("Run batch"))
	require.NoError(t, err)

	assert.False(t, overlapFailure.Load(), "write_file(/a.txt) and edit_file(/a.txt) overlapped or /b.txt failed to run concurrently")
	assert.Equal(t, []string{"write:/a.txt", "edit:/a.txt"}, pathAOrder)
	assert.Equal(t, []string{"1", "2", "3"}, orderedLog)
}

type afterToolFlagHook struct {
	hook.Noop
	ran *atomic.Bool
}

func (h *afterToolFlagHook) AfterTool(_ context.Context, _ *hook.ToolCall, _ *tools.Result, _ error) error {
	h.ran.Store(true)
	return nil
}
