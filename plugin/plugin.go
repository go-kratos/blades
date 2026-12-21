package plugin

import (
	"context"

	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

// Plugin is a modular capability unit that extends an Agent across prompts,
// tools, turn-level disclosure and inline anchoring, policies, and hooks.
type Plugin interface {
	Name() string
}

// Base is an embeddable helper providing a Plugin's Name().
type Base struct {
	name string
}

// NewBase constructs an embeddable Base with the given plugin identifier.
func NewBase(name string) Base {
	return Base{name: name}
}

// Name returns the plugin identifier.
func (b Base) Name() string { return b.name }

// SetName updates the embedded plugin identifier (typically inside a WithName option).
func (b *Base) SetName(name string) { b.name = name }

// Validator is an optional interface implemented by plugins that validate
// configuration during blades.NewAgent or blades.Fork.
type Validator interface {
	Validate() error
}

// Merger is an optional interface implemented by plugins that combine multiple
// registrations sharing the same Name() (for example, appending skills when
// forking an existing agent).
type Merger interface {
	Merge(other Plugin) (Plugin, error)
}

// Runner is an optional interface implemented by plugins that allocate
// isolated per-run state at the start of each Agent.Run invocation. Plugins
// that do not implement Runner are shared across runs directly.
type Runner interface {
	NewRun(ctx context.Context) (Plugin, error)
}

// Describer is an optional interface implemented by plugins that expose a short
// summary for the <tools> system block when no detailed Prompt() is provided.
type Describer interface {
	Description() string
}

// PromptProvider contributes system prompt instructions wrapped inside the
// <tools><tool name="..."><tool.instructions>...</tool.instructions></tool></tools>
// block in model requests.
type PromptProvider interface {
	Prompt() prompt.Builder
}

// FirstUserPromptProvider contributes static context prepended to the first
// user message in the model request view (leaving Request.System and stored
// session messages untouched, matching LobeHub's BaseFirstUserContentProvider).
type FirstUserPromptProvider interface {
	FirstUserPrompt() prompt.Builder
}

// ToolProvider contributes plugin-owned tools to the agent's candidate tool pool.
type ToolProvider interface {
	Tools() []tools.Tool
}

// ResolverProvider contributes a lazy or dynamic tools.Resolver to the agent.
type ResolverProvider interface {
	Resolver() tools.Resolver
}

// PolicyProvider contributes a tool invocation policy chained ahead of the
// agent's own policy.
type PolicyProvider interface {
	Policy() policy.Policy
}

// HookProvider contributes lifecycle callbacks around turns, model calls, and
// tool executions.
type HookProvider interface {
	Hook() hook.Hook
}

// TurnContext carries the message history snapshot and current candidate tool
// surface being planned for a single model call and its resulting tool wave.
type TurnContext struct {
	Messages []*model.Message
	Tools    []tools.Tool
	Resolver tools.Resolver
}

// TurnPlan holds the visible tools, scoped resolver, and inline tool anchors
// computed for one turn.
type TurnPlan struct {
	Tools    []tools.Tool
	Resolver tools.Resolver
	Anchors  model.ToolAnchors
}

// TurnPlanner dynamically shapes tool visibility, lazy tool resolution, and
// inline tool anchoring per turn (evaluated pre-compaction for token accounting
// and post-compaction for the final model request and frozen tool wave).
type TurnPlanner interface {
	PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error)
}

// TurnPlannerFunc adapts a function to TurnPlanner.
type TurnPlannerFunc func(ctx context.Context, turn TurnContext) (TurnPlan, error)

// PlanTurn implements TurnPlanner.
func (f TurnPlannerFunc) PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error) {
	if f == nil {
		return TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	return f(ctx, turn)
}
