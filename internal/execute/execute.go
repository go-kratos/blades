package execute

import (
	"context"
	"errors"
	"sync"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/event"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/tools"
)

// Result is the normalized outcome of one tool invocation.
type Result struct {
	content.ToolResult
	State  any
	Err    error
	Action event.Action
}

type cachedLookup struct {
	tool tools.Tool
	err  error
}

// Runtime normalizes tool invocation details without owning Agent Loop events.
type Runtime struct {
	mu       *sync.Mutex
	tools    map[string]tools.Tool
	resolved map[string]cachedLookup
	resolver tools.Resolver
	policy   policy.Policy
}

// NewRuntime creates a tool execution runtime for a resolved tool set.
func NewRuntime(allTools []tools.Tool, resolver tools.Resolver, p policy.Policy) Runtime {
	return Runtime{
		mu:       &sync.Mutex{},
		tools:    toolsByName(allTools),
		resolved: make(map[string]cachedLookup),
		resolver: resolver,
		policy:   p,
	}
}

// Tool returns a resolved tool by name.
func (r Runtime) Tool(ctx context.Context, name string) tools.Tool {
	tool, _ := r.resolveTool(ctx, name)
	return tool
}

// Call executes one tool call with policy checks and normalized errors.
func (r Runtime) Call(ctx context.Context, call content.ToolUse) Result {
	return r.executeSingle(ctx, call)
}

// ExtractToolUses extracts ToolUse parts from an assistant message.
func ExtractToolUses(msg *model.Message) []content.ToolUse {
	if msg == nil {
		return nil
	}
	var calls []content.ToolUse
	for _, p := range msg.Parts {
		if tu, ok := p.(content.ToolUse); ok {
			calls = append(calls, tu)
		}
	}
	return calls
}

func toolsByName(allTools []tools.Tool) map[string]tools.Tool {
	toolMap := make(map[string]tools.Tool, len(allTools))
	for _, t := range allTools {
		if t == nil {
			continue
		}
		toolMap[t.Spec().Name] = t
	}
	return toolMap
}

func (r Runtime) resolveTool(ctx context.Context, name string) (tools.Tool, error) {
	r.mu.Lock()
	if tool := r.tools[name]; tool != nil {
		r.mu.Unlock()
		return tool, nil
	}
	if hit, ok := r.resolved[name]; ok {
		r.mu.Unlock()
		return hit.tool, hit.err
	}
	r.mu.Unlock()
	if r.resolver == nil {
		return nil, nil
	}
	tool, err := r.resolver.Resolve(ctx, name)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolved[name] = cachedLookup{tool: tool, err: err}
	if err == nil && tool != nil {
		r.tools[name] = tool
		if specName := tool.Spec().Name; specName != "" {
			r.tools[specName] = tool
		}
	}
	return tool, err
}

func (r Runtime) executeSingle(ctx context.Context, call content.ToolUse) Result {
	tool, resolveErr := r.resolveTool(ctx, call.Name)
	if tool == nil {
		if feedback, ok := tools.IsResolveFeedback(resolveErr); ok && feedback.Message != "" {
			return Result{
				ToolResult: content.ToolResult{
					ID:      call.ID,
					Name:    call.Name,
					Parts:   []content.Part{content.Text{Text: feedback.Message}},
					IsError: true,
				},
				Err: resolveErr,
			}
		}
		err := errors.New("tool not found: " + call.Name)
		return Result{
			ToolResult: content.ToolResult{ID: call.ID, Name: call.Name, Parts: []content.Part{content.Text{Text: "tool not found: " + call.Name}}, IsError: true},
			Err:        err,
		}
	}

	input := call.Input
	if r.policy != nil {
		decision, err := r.policy.Check(ctx, policy.ToolRequest{Tool: tool, Input: input})
		if err != nil {
			return toolErrorResult(call, err.Error(), err)
		}
		switch decision.Action {
		case policy.Allow:
		case policy.Deny:
			reason := decision.Reason
			if reason == "" {
				reason = "denied by policy"
			}
			return toolErrorResult(call, reason, errors.New(reason))
		case policy.Ask:
			reason := decision.Reason
			if reason == "" {
				reason = "requires approval by policy"
			}
			return toolErrorResult(call, reason, errors.New(reason))
		case policy.Modify:
			if decision.Modified == nil {
				return toolErrorResult(call, "policy modify missing request", errors.New("policy modify missing request"))
			}
			if decision.Modified.Tool == nil || decision.Modified.Tool.Spec().Name != tool.Spec().Name {
				return toolErrorResult(call, "policy modify changed tool", errors.New("policy modify changed tool"))
			}
			tool = decision.Modified.Tool
			input = decision.Modified.Input
		default:
			return toolErrorResult(call, "unknown policy action: "+string(decision.Action), errors.New("unknown policy action: "+string(decision.Action)))
		}
	}

	tc := &toolCtx{id: call.ID, spec: tool.Spec()}
	res, err := tool.Handle(tools.NewContext(ctx, tc), input)
	if err != nil {
		if le, ok := tools.IsLoopExit(err); ok {
			return Result{
				ToolResult: content.ToolResult{ID: call.ID, Name: call.Name, Parts: []content.Part{content.Text{Text: "loop exit"}}},
				Action:     event.LoopExit{Escalate: le.Escalate},
			}
		}
		if h, ok := tools.IsHandoff(err); ok {
			return Result{
				ToolResult: content.ToolResult{ID: call.ID, Name: call.Name, Parts: []content.Part{content.Text{Text: "handoff to " + h.Agent}}},
				Action:     event.Handoff{Agent: h.Agent},
			}
		}
		return Result{
			ToolResult: content.ToolResult{ID: call.ID, Name: call.Name, Parts: []content.Part{content.Text{Text: "tool error: " + err.Error()}}, IsError: true},
			Err:        err,
		}
	}

	if res == nil {
		res = &tools.Result{}
	}
	return Result{
		ToolResult: content.ToolResult{ID: call.ID, Name: call.Name, Parts: res.Parts},
		State:      res.State,
	}
}

func toolErrorResult(call content.ToolUse, text string, err error) Result {
	return Result{
		ToolResult: content.ToolResult{ID: call.ID, Name: call.Name, Parts: []content.Part{content.Text{Text: text}}, IsError: true},
		Err:        err,
	}
}

type toolCtx struct {
	id   string
	spec tools.ToolSpec
}

func (t *toolCtx) ID() string           { return t.id }
func (t *toolCtx) Spec() tools.ToolSpec { return t.spec }
