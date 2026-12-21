package blades

import (
	"context"
	"maps"
	"slices"

	"github.com/go-kratos/blades/compact"
	"github.com/go-kratos/blades/event"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/session"
	"github.com/go-kratos/blades/tools"
	"github.com/google/jsonschema-go/jsonschema"
)

// Agent is the core interface for all agents in the system.
type Agent interface {
	Name() string
	Description() string
	Run(ctx context.Context, input <-chan event.Input) (<-chan event.Output, error)
}

// Schemaer is an optional interface that agents can implement to
// expose input/output JSON schemas for structured tool integration.
type Schemaer interface {
	InputSchema() *jsonschema.Schema
	OutputSchema() *jsonschema.Schema
}

// llmAgent is the default Agent implementation backed by an LLM provider.
type llmAgent struct {
	name           string
	description    string
	inputSchema    *jsonschema.Schema
	outputSchema   *jsonschema.Schema
	hooks          []hook.Hook
	tools          []tools.Tool
	plugins        []plugin.Plugin
	resolver       tools.Resolver
	provider       model.Provider
	promptBuilders []prompt.Builder
	compactor      compact.Compactor
	contextWindow  model.ContextWindow
	tokenCounter   model.TokenCounter
	policy         policy.Policy
	featureGates   map[string]bool
	features       model.Features
	thinkingAsText bool
}

// NewAgent creates a new default LLM-backed Agent.
func NewAgent(name string, opts ...AgentOption) (Agent, error) {
	a := &llmAgent{
		name:          name,
		tokenCounter:  model.ApproxTokenCounter{},
		contextWindow: model.ContextWindow{MaxTokens: 128_000, OutputTokens: 8_192},
		features:      model.DisabledFeatures(),
	}
	for _, opt := range opts {
		opt(a)
	}
	if a.provider == nil {
		return nil, ErrModelProviderRequired
	}
	if err := a.configurePlugins(); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *llmAgent) configurePlugins() error {
	a.features = model.NewFeatures(a.featureGates, plugin.ToolNamespaceFeatureSpec)
	compiled, err := plugin.CompileWithFeatures(a.plugins, a.features)
	if err != nil {
		return err
	}
	a.plugins = compiled
	return nil
}

// Name returns the name of the agent.
func (a *llmAgent) Name() string { return a.name }

// Description returns a brief description of the agent's purpose and capabilities.
func (a *llmAgent) Description() string { return a.description }

// InputSchema returns the JSON schema for the agent's input.
func (a *llmAgent) InputSchema() *jsonschema.Schema { return a.inputSchema }

// OutputSchema returns the JSON schema for the agent's output.
func (a *llmAgent) OutputSchema() *jsonschema.Schema { return a.outputSchema }

// Run implements the Agent interface.
func (a *llmAgent) Run(ctx context.Context, input <-chan event.Input) (<-chan event.Output, error) {
	sess := session.Ensure(ctx)
	ctx = session.NewContext(ctx, sess)
	ctx = NewContext(ctx, newRunningAgent(ctx, a))

	runPlugins, err := plugin.StartRun(ctx, a.plugins)
	if err != nil {
		return nil, err
	}
	resolver := plugin.CollectResolverWithFeatures(a.resolver, runPlugins, a.features)
	pluginTools := plugin.CollectToolsWithFeatures(runPlugins, a.features)
	allTools, err := resolveInitialTools(ctx, a.tools, resolver, pluginTools)
	if err != nil {
		return nil, err
	}

	output := make(chan event.Output, 64)
	l := &agentLoop{
		agent:       a,
		ctx:         ctx,
		output:      output,
		plugins:     runPlugins,
		pluginTools: pluginTools,
		resolver:    resolver,
		hooks:       plugin.CollectHooks(a.hooks, runPlugins),
		policy:      plugin.CollectPolicy(a.policy, runPlugins),
		allTools:    allTools,
		sess:        sess,
		inputs:      newInputQueue(ctx, input),
	}
	go l.run()
	return output, nil
}

func resolveInitialTools(
	ctx context.Context,
	baseTools []tools.Tool,
	resolver tools.Resolver,
	pluginTools []tools.Tool,
) ([]tools.Tool, error) {
	allTools := make([]tools.Tool, 0, len(baseTools)+len(pluginTools))
	allTools = append(allTools, baseTools...)
	if resolver != nil {
		resolved, err := resolver.List(ctx)
		if err != nil {
			return nil, err
		}
		allTools = append(allTools, resolved...)
	}
	allTools = append(allTools, pluginTools...)
	return allTools, nil
}

func (a *llmAgent) clone() *llmAgent {
	fork := *a
	fork.hooks = slices.Clone(a.hooks)
	fork.tools = slices.Clone(a.tools)
	fork.plugins = slices.Clone(a.plugins)
	fork.promptBuilders = slices.Clone(a.promptBuilders)
	fork.featureGates = maps.Clone(a.featureGates)
	return &fork
}
