package blades

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
	compiled, err := plugin.CompileWithContext(plugin.CompileContext{
		Features: a.features,
	}, a.plugins)
	if err != nil {
		return err
	}
	a.plugins = compiled
	_, err = a.mergeTools(a.tools, nil, plugin.CollectTools(a.plugins))
	return err
}

func (a *llmAgent) featureEnabled(name string) bool {
	return a.features != nil && a.features.Enabled(name)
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
	resolver := plugin.CollectResolver(a.resolver, runPlugins)
	pluginTools := plugin.CollectTools(runPlugins)
	allTools, err := a.resolveInitialTools(ctx, a.tools, resolver, pluginTools)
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

func (a *llmAgent) resolveInitialTools(
	ctx context.Context,
	baseTools []tools.Tool,
	resolver tools.Resolver,
	pluginTools []tools.Tool,
) ([]tools.Tool, error) {
	var resolved []tools.Tool
	if resolver != nil {
		var err error
		resolved, err = resolver.List(ctx)
		if err != nil {
			return nil, err
		}
	}
	return a.mergeTools(baseTools, resolved, pluginTools)
}

func (a *llmAgent) mergeTools(baseTools, resolvedTools, pluginTools []tools.Tool) ([]tools.Tool, error) {
	total := len(baseTools) + len(resolvedTools) + len(pluginTools)
	allTools := make([]tools.Tool, 0, total)
	seen := make(map[string]string, total)
	suggestNamespace := a != nil && !a.featureEnabled(plugin.FeatureToolNamespace)

	add := func(list []tools.Tool, defaultSource string, defaultIsPlugin bool) error {
		for _, t := range list {
			if t == nil {
				continue
			}
			name := strings.TrimSpace(t.Spec().Name)
			if name == "" {
				continue
			}
			src := defaultSource
			isPlugin := defaultIsPlugin
			if pluginName := plugin.ToolPluginName(t); pluginName != "" {
				src = fmt.Sprintf("plugin %q", pluginName)
				isPlugin = true
			}
			if prev, exists := seen[name]; exists {
				if prev == src {
					return fmt.Errorf("blades: duplicate tool %q in %s", name, src)
				}
				if suggestNamespace && (isPlugin || strings.HasPrefix(prev, "plugin ")) {
					return fmt.Errorf("blades: duplicate tool %q between %s and %s (enable %s to namespace plugin tools)", name, prev, src, plugin.FeatureToolNamespace)
				}
				return fmt.Errorf("blades: duplicate tool %q between %s and %s", name, prev, src)
			}
			seen[name] = src
			allTools = append(allTools, t)
		}
		return nil
	}
	if err := add(baseTools, "agent tools", false); err != nil {
		return nil, err
	}
	if err := add(resolvedTools, "resolver", false); err != nil {
		return nil, err
	}
	if err := add(pluginTools, "plugin tools", true); err != nil {
		return nil, err
	}
	return allTools, nil
}

func (a *llmAgent) clone() *llmAgent {
	fork := *a
	fork.hooks = slices.Clone(a.hooks)
	fork.tools = slices.Clone(a.tools)
	fork.plugins = slices.Clone(a.plugins)
	fork.promptBuilders = slices.Clone(a.promptBuilders)
	return &fork
}
