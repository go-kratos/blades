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

func (b contextBuilder) withDefaults() contextBuilder {
	if b.plugins == nil {
		b.plugins = b.agent.plugins
	}
	if b.resolver == nil {
		b.resolver = plugin.CollectResolver(b.agent.resolver, b.plugins)
	}
	if b.pluginTools == nil {
		b.pluginTools = plugin.CollectTools(b.plugins)
	}
	return b
}

func (b contextBuilder) Build(ctx context.Context) (*model.Request, error) {
	b = b.withDefaults()
	allTools, err := b.resolveAllTools(ctx)
	if err != nil {
		return nil, err
	}
	req, _, err := b.buildTurn(ctx, allTools)
	return req, err
}

func (b contextBuilder) buildTurn(ctx context.Context, allTools []tools.Tool) (*model.Request, plugin.TurnPlan, error) {
	b = b.withDefaults()
	msgs, err := b.sess.Messages(ctx)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}

	promptBuilders := slices.Clone(b.agent.promptBuilders)
	if len(b.plugins) > 0 {
		promptBuilders = append(promptBuilders, plugin.SystemPromptSection(b.plugins))
	}
	systemParts, err := buildSystemParts(ctx, promptBuilders)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}
	system, err := prompt.JoinText(systemParts)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}

	preMsgs, err := plugin.InjectContext(ctx, b.plugins, msgs)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}
	prePlan, err := plugin.PlanTurn(ctx, b.plugins, plugin.TurnContext{
		Messages: preMsgs,
		Tools:    allTools,
		Resolver: b.resolver,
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
	if b.agent.featureEnabled(model.FeaturePromptCache) && b.sess.ID() != "" {
		req.Options = append(req.Options, model.CacheHint{Key: b.sess.ID()})
	}

	reqForCount := *req
	reqForCount.Messages = preMsgs
	compactedMsgs, compacted, err := b.compactIfNeeded(ctx, &reqForCount, msgs)
	if err != nil {
		return nil, plugin.TurnPlan{}, err
	}

	finalMsgs := preMsgs
	finalPlan := prePlan
	if compacted {
		finalMsgs, err = plugin.InjectContext(ctx, b.plugins, compactedMsgs)
		if err != nil {
			return nil, plugin.TurnPlan{}, err
		}
		if len(b.plugins) > 0 {
			finalPlan, err = plugin.PlanTurn(ctx, b.plugins, plugin.TurnContext{
				Messages: finalMsgs,
				Tools:    allTools,
				Resolver: b.resolver,
			})
			if err != nil {
				return nil, plugin.TurnPlan{}, err
			}
			req.Tools = specsFromTools(finalPlan.Tools)
		}
	}
	req.Messages = finalMsgs
	if len(finalPlan.Anchors.Anchors) > 0 {
		req.Options = append(req.Options, finalPlan.Anchors)
	}
	return req, finalPlan, nil
}

func (b contextBuilder) resolveAllTools(ctx context.Context) ([]tools.Tool, error) {
	b = b.withDefaults()
	dyn, ok := b.resolver.(tools.DynamicResolver)
	if !ok {
		if b.allTools != nil {
			return b.allTools, nil
		}
		return resolveInitialTools(ctx, b.agent.tools, b.resolver, b.pluginTools)
	}
	resolved, err := dyn.ListTurn(ctx)
	if err != nil {
		return nil, err
	}
	allTools := make([]tools.Tool, 0, len(b.agent.tools)+len(resolved)+len(b.pluginTools))
	allTools = append(allTools, b.agent.tools...)
	allTools = append(allTools, resolved...)
	allTools = append(allTools, b.pluginTools...)
	return allTools, nil
}

func (b contextBuilder) compactIfNeeded(
	ctx context.Context,
	reqForCount *model.Request,
	rawMessages []*model.Message,
) ([]*model.Message, bool, error) {
	if b.agent.compactor == nil {
		return rawMessages, false, nil
	}
	counter := b.agent.tokenCounter
	if counter == nil {
		counter = model.ApproxTokenCounter{}
	}
	threshold := b.agent.contextWindow.Threshold()
	if threshold > 0 {
		count, err := counter.CountTokens(ctx, reqForCount)
		if err != nil {
			return nil, false, err
		}
		if count.Total() <= threshold {
			return rawMessages, false, nil
		}
	}
	compacted, err := b.agent.compactor.Compact(ctx, compact.Request{
		Messages:     rawMessages,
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
