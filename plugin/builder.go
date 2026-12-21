package plugin

import (
	"context"
	"slices"

	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

// Option configures a declarative Plugin built via New.
type Option func(*declarativePlugin)

type passthroughTurnPlanner struct{}

func (passthroughTurnPlanner) PlanTurn(_ context.Context, turn TurnContext) (TurnPlan, error) {
	return TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
}

type declarativePlugin struct {
	Base
	description      string
	prompts          []prompt.Section
	firstUserPrompts []prompt.Section
	tools            []tools.Tool
	resolver         tools.Resolver
	policies         []policy.Policy
	hooks            []hook.Hook
	turnPlanner      TurnPlanner
	validators       []func() error
}

// New constructs a Plugin from functional capability options.
func New(name string, opts ...Option) Plugin {
	p := &declarativePlugin{
		Base:        NewBase(name),
		turnPlanner: passthroughTurnPlanner{},
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// WithDescription sets a short summary rendered in <tools><tool name="...">...</tool></tools>
// when the plugin has no detailed system prompt instructions.
func WithDescription(description string) Option {
	return func(p *declarativePlugin) {
		p.description = description
	}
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

// WithFirstUserInstruction appends static context prepended to the first user message.
func WithFirstUserInstruction(instruction string) Option {
	return func(p *declarativePlugin) {
		if instruction != "" {
			p.firstUserPrompts = append(p.firstUserPrompts, prompt.Text(instruction))
		}
	}
}

// WithFirstUserPrompt appends a prompt.Builder prepended to the first user message.
func WithFirstUserPrompt(b prompt.Builder) Option {
	return func(p *declarativePlugin) {
		if b != nil {
			p.firstUserPrompts = append(p.firstUserPrompts, b.Build)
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
		p.resolver = ChainResolvers(p.resolver, r)
	}
}

// WithPolicy appends a tool invocation policy owned by the plugin.
func WithPolicy(pol policy.Policy) Option {
	return func(p *declarativePlugin) {
		p.policies = append(p.policies, pol)
	}
}

// WithHook appends a lifecycle hook owned by the plugin.
func WithHook(h hook.Hook) Option {
	return func(p *declarativePlugin) {
		p.hooks = append(p.hooks, h)
	}
}

// WithTurnPlanner configures turn-level tool filtering, resolver wrapping, and inline tool anchoring.
func WithTurnPlanner(tp TurnPlanner) Option {
	return func(p *declarativePlugin) {
		if tp == nil {
			p.turnPlanner = passthroughTurnPlanner{}
			return
		}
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

func (p *declarativePlugin) Description() string { return p.description }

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

func (p *declarativePlugin) FirstUserPrompt() prompt.Builder {
	if len(p.firstUserPrompts) == 0 {
		return nil
	}
	return prompt.New(p.firstUserPrompts...)
}

func (p *declarativePlugin) Tools() []tools.Tool {
	return slices.Clone(p.tools)
}

func (p *declarativePlugin) Resolver() tools.Resolver {
	return p.resolver
}

func (p *declarativePlugin) Policy() policy.Policy {
	return ChainPolicies(p.policies...)
}

func (p *declarativePlugin) Hook() hook.Hook {
	return ChainHooks(p.hooks...)
}

func (p *declarativePlugin) PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error) {
	return p.turnPlanner.PlanTurn(ctx, turn)
}
