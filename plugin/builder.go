package plugin

import (
	"context"

	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

// Option configures a declarative Plugin built via New.
type Option func(*declarativePlugin)

type declarativePlugin struct {
	Base
	prompts     []prompt.Section
	tools       []tools.Tool
	resolver    tools.Resolver
	policies    []policy.Policy
	hooks       []hook.Hook
	turnPlanner TurnPlanner
	validators  []func() error
}

// New constructs a Plugin from functional capability options.
func New(name string, opts ...Option) Plugin {
	p := &declarativePlugin{Base: NewBase(name)}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// WithInstruction appends a static system prompt instruction owned by the plugin.
func WithInstruction(instruction string) Option {
	return func(p *declarativePlugin) {
		if instruction != "" {
			p.prompts = append(p.prompts, prompt.Text(instruction))
		}
	}
}

// WithPrompt appends a dynamic or static prompt.Builder owned by the plugin.
func WithPrompt(b prompt.Builder) Option {
	return func(p *declarativePlugin) {
		if b != nil {
			p.prompts = append(p.prompts, b.Build)
		}
	}
}

// WithTools appends plugin-owned tools.
func WithTools(ts ...tools.Tool) Option {
	return func(p *declarativePlugin) {
		for _, t := range ts {
			if t != nil {
				p.tools = append(p.tools, t)
			}
		}
	}
}

// WithResolver sets or chains a dynamic tools.Resolver owned by the plugin.
func WithResolver(r tools.Resolver) Option {
	return func(p *declarativePlugin) {
		if r == nil {
			return
		}
		if p.resolver == nil {
			p.resolver = r
		} else {
			p.resolver = ChainResolvers(p.resolver, r)
		}
	}
}

// WithPolicy appends a tool invocation policy owned by the plugin.
func WithPolicy(pol policy.Policy) Option {
	return func(p *declarativePlugin) {
		if pol != nil {
			p.policies = append(p.policies, pol)
		}
	}
}

// WithHook appends a lifecycle hook owned by the plugin.
func WithHook(h hook.Hook) Option {
	return func(p *declarativePlugin) {
		if h != nil {
			p.hooks = append(p.hooks, h)
		}
	}
}

// WithTurnPlanner configures turn-level tool filtering, resolver wrapping, and inline tool anchoring.
func WithTurnPlanner(tp TurnPlanner) Option {
	return func(p *declarativePlugin) {
		p.turnPlanner = tp
	}
}

// WithTurnPlannerFunc configures a TurnPlanner from a function.
func WithTurnPlannerFunc(fn TurnPlannerFunc) Option {
	return WithTurnPlanner(fn)
}

// WithValidator appends a construction-time validation check run during NewAgent / Fork.
func WithValidator(fn func() error) Option {
	return func(p *declarativePlugin) {
		if fn != nil {
			p.validators = append(p.validators, fn)
		}
	}
}

func (p *declarativePlugin) Validate() error {
	for _, fn := range p.validators {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

func (p *declarativePlugin) Prompt() prompt.Builder {
	if len(p.prompts) == 0 {
		return nil
	}
	return prompt.New(p.prompts...)
}

func (p *declarativePlugin) Tools() []tools.Tool {
	if len(p.tools) == 0 {
		return nil
	}
	out := make([]tools.Tool, len(p.tools))
	copy(out, p.tools)
	return out
}

func (p *declarativePlugin) Resolver() tools.Resolver {
	return p.resolver
}

func (p *declarativePlugin) Policy() policy.Policy {
	switch len(p.policies) {
	case 0:
		return nil
	case 1:
		return p.policies[0]
	default:
		return policy.Chain(p.policies...)
	}
}

func (p *declarativePlugin) Hook() hook.Hook {
	switch len(p.hooks) {
	case 0:
		return nil
	case 1:
		return p.hooks[0]
	default:
		return chainHooks(p.hooks)
	}
}

func (p *declarativePlugin) PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error) {
	if p.turnPlanner == nil {
		return TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	return p.turnPlanner.PlanTurn(ctx, turn)
}

type compositeHook struct {
	hooks []hook.Hook
}

func chainHooks(hooks []hook.Hook) hook.Hook {
	cp := make([]hook.Hook, len(hooks))
	copy(cp, hooks)
	return compositeHook{hooks: cp}
}

func (c compositeHook) BeforeModel(ctx context.Context, req *model.Request) error {
	for _, h := range c.hooks {
		if err := h.BeforeModel(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) AfterModel(ctx context.Context, req *model.Request, resp *model.Response, callErr error) error {
	for _, h := range c.hooks {
		if err := h.AfterModel(ctx, req, resp, callErr); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) BeforeTool(ctx context.Context, call *hook.ToolCall) error {
	for _, h := range c.hooks {
		if err := h.BeforeTool(ctx, call); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) AfterTool(ctx context.Context, call *hook.ToolCall, res *tools.Result, callErr error) error {
	for _, h := range c.hooks {
		if err := h.AfterTool(ctx, call, res, callErr); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) BeforeTurn(ctx context.Context, t *hook.Turn) error {
	for _, h := range c.hooks {
		if err := h.BeforeTurn(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) AfterTurn(ctx context.Context, t *hook.Turn, summary *hook.TurnSummary, turnErr error) error {
	for _, h := range c.hooks {
		if err := h.AfterTurn(ctx, t, summary, turnErr); err != nil {
			return err
		}
	}
	return nil
}
