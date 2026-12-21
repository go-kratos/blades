package blades

import (
	"context"
	"slices"

	"github.com/go-kratos/blades/compact"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/session"
	"github.com/go-kratos/blades/tools"
)

type contextBuilder struct {
	agent       *llmAgent
	sess        session.Session
	plugins     []plugin.Plugin
	pluginTools []tools.Tool
	resolver    tools.Resolver
	allTools    []tools.Tool
}

func (b contextBuilder) Build(ctx context.Context) (*model.Request, error) {
	allTools, err := b.resolveAllTools(ctx)
	if err != nil {
		return nil, err
	}
	req, _, err := b.buildTurn(ctx, allTools)
	return req, err
}

func (b contextBuilder) buildTurn(ctx context.Context, allTools []tools.Tool) (*model.Request, plugin.TurnPlan, error) {
	msgs, err := b.sess.Messages(ctx)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}

	plugins := b.effectivePlugins()
	resolver := b.effectiveResolver(plugins)

	promptBuilders := slices.Clone(b.agent.promptBuilders)
	promptBuilders = append(promptBuilders, plugin.CollectPrompts(plugins)...)
	systemParts, err := buildSystemParts(ctx, promptBuilders)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}
	system, err := prompt.JoinText(systemParts)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}

	prePlan, err := plugin.PlanTurn(ctx, plugins, plugin.TurnContext{
		Messages: msgs,
		Tools:    allTools,
		Resolver: resolver,
	})
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}

	req := &model.Request{
		Model:    b.agent.provider.Name(),
		Tools:    specsFromTools(prePlan.Tools),
		System:   system,
		Messages: msgs,
	}
	if b.agent.outputSchema != nil {
		req.Options = append(req.Options, model.ResponseFormat{
			Schema: b.agent.outputSchema,
			Strict: true,
		})
	}

	compactedMsgs, compacted, err := b.compactIfNeeded(ctx, req)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}
	req.Messages = compactedMsgs

	finalPlan := prePlan
	if compacted && len(plugins) > 0 {
		finalPlan, err = plugin.PlanTurn(ctx, plugins, plugin.TurnContext{
			Messages: compactedMsgs,
			Tools:    allTools,
			Resolver: resolver,
		})
		if err != nil {
			return nil, plugin.TurnPlan{}, err
		}
		req.Tools = specsFromTools(finalPlan.Tools)
	}
	if len(finalPlan.Anchors.Anchors) > 0 {
		req.Options = append(req.Options, finalPlan.Anchors)
	}
	return req, finalPlan, nil
}

func (b contextBuilder) effectivePlugins() []plugin.Plugin {
	if b.plugins != nil {
		return b.plugins
	}
	if b.agent != nil {
		return b.agent.plugins
	}
	return nil
}

func (b contextBuilder) effectiveResolver(plugins []plugin.Plugin) tools.Resolver {
	if b.resolver != nil {
		return b.resolver
	}
	if b.agent != nil {
		return plugin.CollectResolver(b.agent.resolver, plugins)
	}
	return plugin.CollectResolver(nil, plugins)
}

func (b contextBuilder) effectivePluginTools(plugins []plugin.Plugin) []tools.Tool {
	if b.pluginTools != nil {
		return b.pluginTools
	}
	return plugin.CollectTools(plugins)
}

func (b contextBuilder) resolveAllTools(ctx context.Context) ([]tools.Tool, error) {
	if b.agent == nil {
		return b.allTools, nil
	}
	plugins := b.effectivePlugins()
	resolver := b.effectiveResolver(plugins)
	pluginTools := b.effectivePluginTools(plugins)

	dyn, ok := resolver.(tools.DynamicResolver)
	if !ok {
		if b.allTools != nil {
			return b.allTools, nil
		}
		return resolveInitialTools(ctx, b.agent.tools, resolver, pluginTools)
	}
	resolved, err := dyn.ListTurn(ctx)
	if err != nil {
		return nil, err
	}
	allTools := make([]tools.Tool, 0, len(b.agent.tools)+len(resolved)+len(pluginTools))
	allTools = append(allTools, b.agent.tools...)
	allTools = append(allTools, resolved...)
	allTools = append(allTools, pluginTools...)
	return allTools, nil
}

func (b contextBuilder) compactIfNeeded(ctx context.Context, req *model.Request) ([]*model.Message, bool, error) {
	if b.agent.compactor == nil {
		return req.Messages, false, nil
	}
	counter := b.agent.tokenCounter
	if counter == nil {
		counter = model.ApproxTokenCounter{}
	}
	threshold := b.agent.contextWindow.Threshold()
	if threshold > 0 {
		count, err := counter.CountTokens(ctx, req)
		if err != nil {
			return nil, false, err
		}
		if count.Total() <= threshold {
			return req.Messages, false, nil
		}
	}
	compacted, err := b.agent.compactor.Compact(ctx, compact.Request{
		Messages:     req.Messages,
		TokenCounter: counter,
	})
	if err != nil {
		return nil, false, err
	}
	return compacted, true, nil
}

func buildSystemParts(ctx context.Context, builders []prompt.Builder) ([]content.Part, error) {
	var systemParts []content.Part
	for _, builder := range builders {
		if builder == nil {
			continue
		}
		parts, err := builder.Build(ctx)
		if err != nil {
			return nil, err
		}
		systemParts = append(systemParts, parts...)
	}
	return systemParts, nil
}

func specsFromTools(allTools []tools.Tool) []tools.ToolSpec {
	toolSpecs := make([]tools.ToolSpec, 0, len(allTools))
	for _, tool := range allTools {
		if tool == nil {
			continue
		}
		toolSpecs = append(toolSpecs, tool.Spec())
	}
	return toolSpecs
}
