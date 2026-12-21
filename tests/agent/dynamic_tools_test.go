package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tests/dummyprovider"
	"github.com/go-kratos/blades/tools"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type activatorResolver struct {
	mu          sync.Mutex
	upfront     []tools.Tool
	deferred    map[string]tools.Tool
	activeOrder []string
	activeSet   map[string]struct{}
	anchors     []model.ToolAnchor
	listCalls   atomic.Int32
	turnCalls   atomic.Int32
}

func newActivatorResolver(deferred ...tools.Tool) *activatorResolver {
	r := &activatorResolver{
		deferred:  make(map[string]tools.Tool, len(deferred)),
		activeSet: make(map[string]struct{}),
	}
	for _, t := range deferred {
		r.deferred[t.Spec().Name] = t
	}
	r.upfront = []tools.Tool{activateToolsTool{resolver: r}}
	return r
}

func (r *activatorResolver) List(context.Context) ([]tools.Tool, error) {
	r.listCalls.Add(1)
	return append([]tools.Tool(nil), r.upfront...), nil
}

func (r *activatorResolver) ListTurn(context.Context) ([]tools.Tool, error) {
	r.turnCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]tools.Tool, 0, len(r.upfront)+len(r.activeOrder))
	out = append(out, r.upfront...)
	for _, name := range r.activeOrder {
		if t := r.deferred[name]; t != nil {
			out = append(out, t)
		}
	}
	return out, nil
}

func (r *activatorResolver) Resolve(_ context.Context, name string) (tools.Tool, error) {
	for _, t := range r.upfront {
		if t.Spec().Name == name {
			return t, nil
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.activeSet[name]; ok {
		return r.deferred[name], nil
	}
	if _, deferred := r.deferred[name]; deferred {
		return nil, &tools.ErrResolveFeedback{
			Message: fmt.Sprintf("Tool %q is not activated yet. Call activate_tools with [%q] first.", name, name),
		}
	}
	return nil, nil
}

func (r *activatorResolver) activate(callID string, names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var added []string
	for _, name := range names {
		if _, exists := r.deferred[name]; !exists {
			continue
		}
		if _, active := r.activeSet[name]; active {
			continue
		}
		r.activeSet[name] = struct{}{}
		r.activeOrder = append(r.activeOrder, name)
		added = append(added, name)
	}
	if len(added) > 0 && callID != "" {
		r.anchors = append(r.anchors, model.ToolAnchor{
			AfterToolCallID: callID,
			ToolNames:       added,
		})
	}
}

func (r *activatorResolver) currentAnchors() []model.ToolAnchor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]model.ToolAnchor(nil), r.anchors...)
}

type activateToolsTool struct {
	resolver *activatorResolver
}

func (activateToolsTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        "activate_tools",
		Description: "Activate deferred tools by name.",
		InputSchema: &jsonschema.Schema{Type: "object"},
	}
}

func (t activateToolsTool) Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	var req struct {
		Names []string `json:"names"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	var callID string
	if tc, ok := tools.FromContext(ctx); ok {
		callID = tc.ID()
	}
	t.resolver.activate(callID, req.Names)
	return tools.TextResult("activated"), nil
}

type anchorHook struct {
	hook.Noop
	resolver  *activatorResolver
	sessionID string
}

func (h *anchorHook) BeforeModel(_ context.Context, req *model.Request) error {
	req.Options = append(req.Options,
		model.CacheHint{Scope: model.CacheScopeMessage, Key: h.sessionID},
		model.ToolAnchors{Anchors: h.resolver.currentAnchors()},
	)
	return nil
}

func TestDynamicResolverWithResolveFeedbackAndToolAnchors(t *testing.T) {
	t.Parallel()

	sqlTool := &countedSkillTool{name: "sql_query"}
	resolver := newActivatorResolver(sqlTool)
	capture := &skillRequestCapture{}

	provider := dummyprovider.New(
		// Turn 1: model calls sql_query prematurely -> gets ErrResolveFeedback
		dummyprovider.ToolUseResponse("call_premature", "sql_query", json.RawMessage(`{"sql":"SELECT 1"}`)),
		// Turn 2: model follows feedback and calls activate_tools
		dummyprovider.ToolUseResponse("call_activate", "activate_tools", json.RawMessage(`{"names":["sql_query"]}`)),
		// Turn 3: sql_query is now visible in req.Tools and executes
		dummyprovider.ToolUseResponse("call_sql", "sql_query", json.RawMessage(`{"sql":"SELECT 1"}`)),
		// Turn 4: final answer
		dummyprovider.TextResponse("Query returned 1."),
	)

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithToolsResolver(resolver),
		blades.WithHooks(&anchorHook{resolver: resolver, sessionID: "sess-42"}, capture),
	)
	require.NoError(t, err)

	outputs, err := collectAllAgentOutputs(context.Background(), agent, promptInputs("Run SELECT 1"))
	require.NoError(t, err)

	// Verify premature tool call received actionable feedback instead of generic tool not found.
	prematureEnd, found := findToolEnd(outputs, "call_premature")
	require.True(t, found)
	assert.True(t, prematureEnd.IsError)
	assert.Equal(t, `Tool "sql_query" is not activated yet. Call activate_tools with ["sql_query"] first.`, textFromParts(prematureEnd.Parts))

	// Verify sql_query executed once after activation.
	assert.Equal(t, int32(1), sqlTool.calls.Load())
	assert.Equal(t, int32(1), resolver.listCalls.Load(), "List() should only run once at Run() startup")
	assert.Equal(t, int32(4), resolver.turnCalls.Load(), "ListTurn() should run once per model turn")

	requests := capture.Requests()
	require.Len(t, requests, 4)
	assert.Equal(t, []string{"activate_tools"}, toolNames(requests[0].Tools))
	assert.Equal(t, []string{"activate_tools"}, toolNames(requests[1].Tools))
	assert.Equal(t, []string{"activate_tools", "sql_query"}, toolNames(requests[2].Tools))

	baseline, byMsg, _ := model.ResolveToolAnchors(requests[2])
	assert.Equal(t, []string{"activate_tools"}, toolNames(baseline))
	require.Len(t, byMsg, 1)
}
