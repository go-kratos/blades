package plugin

import (
	"context"
	"strings"

	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

type Plugin interface {
	Name() string
}

type Base struct {
	name string
}

func NewBase(name string) Base {
	return Base{name: strings.TrimSpace(name)}
}

func (b Base) Name() string { return b.name }

func (b *Base) SetName(name string) { b.name = strings.TrimSpace(name) }

type Validator interface {
	Validate() error
}

type CompileContext struct {
	Features model.Features
}

func (c CompileContext) Enabled(feature string) bool {
	if c.Features == nil {
		return false
	}
	return c.Features.Enabled(feature)
}

type Compiler interface {
	Compile(ctx CompileContext) Plugin
}

type Merger interface {
	Merge(other Plugin) (Plugin, error)
}

type Runner interface {
	NewRun(ctx context.Context) (Plugin, error)
}

type Describer interface {
	Description() string
}

type DisplayNamer interface {
	DisplayName() string
}

func DisplayName(p Plugin) string {
	if p == nil {
		return ""
	}
	if dn, ok := p.(DisplayNamer); ok {
		if title := strings.TrimSpace(dn.DisplayName()); title != "" {
			return title
		}
	}
	return p.Name()
}

type PromptProvider interface {
	Prompt() prompt.Builder
}

type ContextProvider interface {
	ContextInjector() ContextInjector
}

type ToolProvider interface {
	Tools() []tools.Tool
}

type ResolverProvider interface {
	Resolver() tools.Resolver
}

type PolicyProvider interface {
	Policy() policy.Policy
}

type HookProvider interface {
	Hook() hook.Hook
}

// ModelRequestTransformer prepares the provider request after BeforeModel,
// once per model call. Treat the input and its messages as read-only. Return
// the input unchanged or copy just the fields that need rewriting.
type ModelRequestTransformer interface {
	TransformRequest(ctx context.Context, req *model.Request) (*model.Request, error)
}

// ModelRequestTransformerFunc adapts a function to ModelRequestTransformer.
type ModelRequestTransformerFunc func(context.Context, *model.Request) (*model.Request, error)

func (f ModelRequestTransformerFunc) TransformRequest(ctx context.Context, req *model.Request) (*model.Request, error) {
	if f == nil {
		return req, nil
	}
	return f(ctx, req)
}

type TurnContext struct {
	Messages []*model.Message
	Tools    []tools.Tool
	Resolver tools.Resolver
}

type TurnPlan struct {
	Tools    []tools.Tool
	Resolver tools.Resolver
	Anchors  model.ToolAnchors
}

type TurnPlanner interface {
	PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error)
}

type TurnPlannerFunc func(ctx context.Context, turn TurnContext) (TurnPlan, error)

func (f TurnPlannerFunc) PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error) {
	if f == nil {
		return TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	return f(ctx, turn)
}
