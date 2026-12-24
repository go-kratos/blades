package plugin

import (
	"context"
	"slices"
	"strings"

	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

type Option func(*declarativePlugin)

type passthroughTurnPlanner struct{}

func (passthroughTurnPlanner) PlanTurn(_ context.Context, turn TurnContext) (TurnPlan, error) {
	return TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
}

type declarativePlugin struct {
	Base
	displayName      string
	description      string
	prompts          []prompt.Section
	contextInjectors []ContextInjector
	tools            []tools.Tool
	resolver         tools.Resolver
	policies         []policy.Policy
	hooks            []hook.Hook
	transformer      ModelRequestTransformer
	turnPlanner      TurnPlanner
	validators       []func() error
	toolNameMaxLen   int
}

func New(name string, opts ...Option) Plugin {
	p := &declarativePlugin{
		Base:           NewBase(name),
		turnPlanner:    passthroughTurnPlanner{},
		toolNameMaxLen: DefaultToolNameMaxLength,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

func WithDisplayName(displayName string) Option {
	return func(p *declarativePlugin) {
		p.displayName = strings.TrimSpace(displayName)
	}
}

func WithDescription(description string) Option {
	return func(p *declarativePlugin) {
		p.description = description
	}
}

func WithInstruction(instruction string) Option {
	return func(p *declarativePlugin) {
		if instruction != "" {
			p.prompts = append(p.prompts, prompt.Text(instruction))
		}
	}
}

func WithPrompt(b prompt.Builder) Option {
	return func(p *declarativePlugin) {
		if b != nil {
			p.prompts = append(p.prompts, b.Build)
		}
	}
}

func WithContextInjector(inj ContextInjector) Option {
	return func(p *declarativePlugin) {
		p.contextInjectors = append(p.contextInjectors, inj)
	}
}

func WithTools(ts ...tools.Tool) Option {
	return func(p *declarativePlugin) {
		for _, t := range ts {
			if t != nil {
				p.tools = append(p.tools, t)
			}
		}
	}
}

func WithResolver(r tools.Resolver) Option {
	return func(p *declarativePlugin) {
		p.resolver = ChainResolvers(p.resolver, r)
	}
}

func WithPolicy(pol policy.Policy) Option {
	return func(p *declarativePlugin) {
		p.policies = append(p.policies, pol)
	}
}

func WithHook(h hook.Hook) Option {
	return func(p *declarativePlugin) {
		p.hooks = append(p.hooks, h)
	}
}

// WithModelRequestTransformer sets the plugin's provider request transformation.
func WithModelRequestTransformer(transformer ModelRequestTransformer) Option {
	return func(p *declarativePlugin) {
		p.transformer = transformer
	}
}

// WithModelRequestTransformerFunc sets a function as the request transformer.
func WithModelRequestTransformerFunc(fn ModelRequestTransformerFunc) Option {
	return WithModelRequestTransformer(fn)
}

func WithTurnPlanner(tp TurnPlanner) Option {
	return func(p *declarativePlugin) {
		if tp == nil {
			p.turnPlanner = passthroughTurnPlanner{}
			return
		}
		p.turnPlanner = tp
	}
}

func WithTurnPlannerFunc(fn TurnPlannerFunc) Option {
	return WithTurnPlanner(fn)
}

func WithValidator(fn func() error) Option {
	return func(p *declarativePlugin) {
		if fn != nil {
			p.validators = append(p.validators, fn)
		}
	}
}

func WithToolNameMaxLength(maxLen int) Option {
	return func(p *declarativePlugin) {
		if maxLen < 0 {
			maxLen = 0
		}
		p.toolNameMaxLen = maxLen
	}
}

func (p *declarativePlugin) ToolNameMaxLength() int { return p.toolNameMaxLen }

func (p *declarativePlugin) DisplayName() string {
	if p.displayName != "" {
		return p.displayName
	}
	return p.Name()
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

func (p *declarativePlugin) ContextInjector() ContextInjector {
	return ChainContextInjectors(p.contextInjectors...)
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

func (p *declarativePlugin) TransformRequest(ctx context.Context, req *model.Request) (*model.Request, error) {
	if p.transformer == nil {
		return req, nil
	}
	return p.transformer.TransformRequest(ctx, req)
}

func (p *declarativePlugin) PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error) {
	return p.turnPlanner.PlanTurn(ctx, turn)
}
