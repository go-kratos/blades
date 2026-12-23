package activator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

// Engine compiles activation targets for an application-defined plugin.
// It provides tools, turn planning, policies and hooks. The host owns the
// plugin name, system prompt and catalog placement. Engine is safe to reuse
// across runs when its targets are. Activation state lives in the messages.
type Engine struct {
	cfg                config
	rawPlugins         []plugin.Plugin
	targets            []compiledTarget
	targetByID         map[string]compiledTarget
	targetIDByLower    map[string]string
	targetsByLowerName map[string][]string
	targetsByTool      map[string][]string
	gatedToolOwner     map[string]string
	allTargetTools     []tools.Tool
	policy             policy.Policy
	hook               hook.Hook
	err                error
}

type compiledTarget struct {
	id           string
	displayName  string
	description  string
	instructions string
	tools        []tools.Tool
	toolNames    []string
	resolver     tools.Resolver
	source       plugin.Plugin
}

// NewEngine compiles targets with the same options and validation as New.
// Call Validate before use, or embed the engine in a plugin.Validator.
func NewEngine(plugins []plugin.Plugin, opts ...Option) *Engine {
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	return compileEngine(plugins, cfg)
}

func compileEngine(plugins []plugin.Plugin, cfg config) *Engine {
	cfg.name = strings.TrimSpace(cfg.name)
	cfg.toolName = strings.TrimSpace(cfg.toolName)
	p := &Engine{
		cfg:                cfg,
		rawPlugins:         slices.Clone(plugins),
		targetByID:         make(map[string]compiledTarget, len(plugins)),
		targetIDByLower:    make(map[string]string, len(plugins)),
		targetsByLowerName: make(map[string][]string, len(plugins)),
		targetsByTool:      make(map[string][]string),
		gatedToolOwner:     make(map[string]string),
	}
	if cfg.name == "" {
		p.err = errors.New("activator: plugin name must not be empty")
		return p
	}
	if cfg.toolName == "" {
		p.err = errors.New("activator: tool name must not be empty")
		return p
	}

	var catalogPlugins []plugin.Plugin
	for _, raw := range plugins {
		if raw == nil {
			continue
		}
		target, err := p.registerTargetPlugin(raw)
		if err != nil {
			p.err = err
			return p
		}
		catalogPlugins = append(catalogPlugins, target.source)
	}

	p.policy = plugin.CollectPolicy(nil, catalogPlugins)
	p.hook = plugin.ChainHooks(plugin.CollectHooks(nil, catalogPlugins)...)
	return p
}

func (p *Engine) registerTargetPlugin(raw plugin.Plugin) (compiledTarget, error) {
	unwrapped := plugin.UnwrapPlugin(raw)
	if c, ok := unwrapped.(plugin.Compiler); ok {
		unwrapped = c.Compile(p.compileContext())
	}
	if v, ok := unwrapped.(plugin.Validator); ok {
		if err := v.Validate(); err != nil {
			return compiledTarget{}, err
		}
	}

	id := strings.TrimSpace(unwrapped.Name())
	if id == "" {
		return compiledTarget{}, errors.New("activator: target plugin name must not be empty")
	}
	if strings.EqualFold(id, p.cfg.toolName) {
		return compiledTarget{}, fmt.Errorf("activator: plugin %q conflicts with %s", id, p.cfg.toolName)
	}
	lowerID := strings.ToLower(id)
	if existingID, exists := p.targetIDByLower[lowerID]; exists {
		return compiledTarget{}, duplicateTargetPluginError(id, existingID)
	}

	instructions, err := extractPluginInstructions(unwrapped)
	if err != nil {
		return compiledTarget{}, err
	}
	var description string
	if d, ok := unwrapped.(plugin.Describer); ok {
		description = d.Description()
	}

	var rawResolver tools.Resolver
	if rp, ok := unwrapped.(plugin.ResolverProvider); ok {
		rawResolver = rp.Resolver()
	}

	rawTools := plugin.CollectTools([]plugin.Plugin{unwrapped})
	cleanTools, toolNames, err := p.registerTargetTools(id, rawTools)
	if err != nil {
		return compiledTarget{}, err
	}
	if instructions == "" && len(cleanTools) == 0 && rawResolver == nil {
		return compiledTarget{}, fmt.Errorf("activator: plugin %q must provide instructions, a tool, or a resolver", id)
	}

	displayName := plugin.DisplayName(unwrapped)
	ct := compiledTarget{
		id:           id,
		displayName:  displayName,
		description:  description,
		instructions: instructions,
		tools:        cleanTools,
		toolNames:    toolNames,
		resolver:     rawResolver,
		source:       unwrapped,
	}
	p.targets = append(p.targets, ct)
	p.targetByID[id] = ct
	p.targetIDByLower[lowerID] = id
	if lowerName := strings.ToLower(strings.TrimSpace(displayName)); lowerName != "" {
		if !slices.Contains(p.targetsByLowerName[lowerName], id) {
			p.targetsByLowerName[lowerName] = append(p.targetsByLowerName[lowerName], id)
		}
	}
	p.allTargetTools = append(p.allTargetTools, cleanTools...)
	return ct, nil
}

func (p *Engine) compileContext() plugin.CompileContext {
	return plugin.CompileContext{
		Features: model.NewFeatures(
			map[string]bool{
				plugin.FeatureToolNamespace: p.cfg.namespaceTools,
				model.FeatureInlineTools:    p.cfg.inlineTools,
			},
			plugin.ToolNamespaceFeatureSpec,
			model.InlineToolsFeatureSpec,
		),
	}
}

func extractPluginInstructions(p plugin.Plugin) (string, error) {
	prompts := plugin.CollectPrompts([]plugin.Plugin{p})
	if len(prompts) == 0 {
		return "", nil
	}
	parts, err := prompts[0].Build(context.Background())
	if err != nil {
		return "", err
	}
	text, err := prompt.JoinText(parts)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(text), nil
}

func duplicateTargetPluginError(id, existingID string) error {
	if id == existingID {
		return fmt.Errorf("activator: duplicate plugin %q", id)
	}
	return fmt.Errorf("activator: duplicate plugin %q (conflicts with %q)", id, existingID)
}

func (p *Engine) registerTargetTools(id string, rawTools []tools.Tool) ([]tools.Tool, []string, error) {
	var (
		cleanTools  []tools.Tool
		toolNames   []string
		wireActTool = p.WireToolName()
	)
	for _, t := range rawTools {
		if t == nil {
			continue
		}
		origName := strings.TrimSpace(plugin.OriginalToolName(t))
		if origName == "" {
			return nil, nil, fmt.Errorf("activator: plugin %q contains a tool with empty Name", id)
		}
		scopedTool := p.prepareTargetTool(t, id)
		specName := strings.TrimSpace(scopedTool.Spec().Name)
		if specName == wireActTool {
			return nil, nil, fmt.Errorf("activator: plugin %q tool %q conflicts with %s", id, specName, wireActTool)
		}
		if owner, taken := p.gatedToolOwner[specName]; taken && owner != id {
			return nil, nil, fmt.Errorf("activator: tool %q is claimed by both %q and %q", specName, owner, id)
		}
		p.gatedToolOwner[specName] = id
		cleanTools = append(cleanTools, scopedTool)
		if !slices.Contains(toolNames, specName) {
			toolNames = append(toolNames, specName)
			p.targetsByTool[specName] = append(p.targetsByTool[specName], id)
		}
		if origName != specName && !slices.Contains(p.targetsByTool[origName], id) {
			p.targetsByTool[origName] = append(p.targetsByTool[origName], id)
		}
	}
	return cleanTools, toolNames, nil
}

func (p *Engine) prepareTargetTool(t tools.Tool, pluginID string) tools.Tool {
	if p.cfg.namespaceTools {
		return plugin.MangleToolWithMaxLen(t, pluginID, p.cfg.toolNameMaxLen)
	}
	return plugin.TagTool(t, pluginID)
}

// Catalog returns the compiled targets in registration order. Treat the
// plugins as read-only. Modifying the slice does not change the engine.
func (p *Engine) Catalog() []plugin.Plugin {
	out := make([]plugin.Plugin, len(p.targets))
	for i, target := range p.targets {
		out[i] = target.source
	}
	return out
}

func (p *Engine) ToolName() string { return p.cfg.toolName }

func (p *Engine) WireToolName() string {
	if !p.cfg.namespaceTools {
		return p.cfg.toolName
	}
	return plugin.MangleToolNameWithMaxLen(p.cfg.name, p.cfg.toolName, p.cfg.toolNameMaxLen)
}

func (p *Engine) ToolNameMaxLength() int { return p.cfg.toolNameMaxLen }

// Compile returns an engine for the agent's feature set. A host compiler
// should wrap the returned engine in its own plugin.
func (p *Engine) Compile(ctx plugin.CompileContext) *Engine {
	ns := ctx.Enabled(plugin.FeatureToolNamespace)
	inline := ctx.Enabled(model.FeatureInlineTools)
	if p.cfg.namespaceTools == ns && p.cfg.inlineTools == inline {
		return p
	}
	nextCfg := p.cfg
	nextCfg.namespaceTools = ns
	nextCfg.inlineTools = inline
	return compileEngine(p.rawPlugins, nextCfg)
}

func (p *Engine) Validate() error { return p.err }

func (p *Engine) Policy() policy.Policy { return p.policy }

func (p *Engine) Hook() hook.Hook { return p.hook }

// NewRun starts run-scoped targets and returns their compiled engine.
func (p *Engine) NewRun(ctx context.Context) (*Engine, error) {
	if p.err != nil {
		return nil, p.err
	}
	if !hasRunnerPlugin(p.rawPlugins) {
		return p, nil
	}
	runPlugins, err := plugin.StartRun(ctx, p.rawPlugins)
	if err != nil {
		return nil, err
	}
	compiled := compileEngine(runPlugins, p.cfg)
	if compiled.err != nil {
		return nil, compiled.err
	}
	return compiled, nil
}

func hasRunnerPlugin(plugins []plugin.Plugin) bool {
	for _, raw := range plugins {
		if _, ok := plugin.UnwrapPlugin(raw).(plugin.Runner); ok {
			return true
		}
	}
	return false
}

// Merge combines engines for two instances of the same host plugin.
func (p *Engine) Merge(o *Engine) (*Engine, error) {
	if p.cfg.name != o.cfg.name {
		return nil, fmt.Errorf("activator: cannot merge %q with %q", p.cfg.name, o.cfg.name)
	}
	if p.err != nil {
		return nil, p.err
	}
	if o.err != nil {
		return nil, o.err
	}
	mergedCfg, err := mergeActivatorConfig(p.cfg.name, p.cfg, o.cfg)
	if err != nil {
		return nil, err
	}
	combined := append(slices.Clone(p.rawPlugins), o.rawPlugins...)
	merged := compileEngine(combined, mergedCfg)
	if merged.err != nil {
		return nil, merged.err
	}
	return merged, nil
}

func mergeActivatorConfig(name string, base, other config) (config, error) {
	if base.toolName != other.toolName {
		return config{}, fmt.Errorf("activator: cannot merge plugins %q with conflicting tool names %q and %q", name, base.toolName, other.toolName)
	}
	if base.customInstruction && other.customInstruction && base.systemInstruction != other.systemInstruction {
		return config{}, fmt.Errorf("activator: cannot merge plugins %q with conflicting system instructions", name)
	}
	if !base.customInstruction && other.customInstruction {
		base.customInstruction = true
		base.systemInstruction = other.systemInstruction
	}
	base.anchorInstructions = base.anchorInstructions || other.anchorInstructions
	base.inlineTools = base.inlineTools || other.inlineTools
	if base.toolNameMaxLen != other.toolNameMaxLen {
		if base.toolNameMaxLen != plugin.DefaultToolNameMaxLength && other.toolNameMaxLen != plugin.DefaultToolNameMaxLength {
			return config{}, fmt.Errorf("activator: cannot merge plugins %q with conflicting tool name max lengths", name)
		}
		if base.toolNameMaxLen == plugin.DefaultToolNameMaxLength {
			base.toolNameMaxLen = other.toolNameMaxLen
		}
	}
	return base, nil
}

// TargetTools returns only the static target tools. Hosts that supply their
// own activation tool can register these and use State.Plan and State.Activate.
func (p *Engine) TargetTools() []tools.Tool {
	return slices.Clone(p.allTargetTools)
}

// Tools supplies the standard activation tool and the gated static tools.
// Register it together with PlanTurn so inactive targets stay hidden.
func (p *Engine) Tools() []tools.Tool {
	if p.err != nil || len(p.targets) == 0 {
		return nil
	}
	out := make([]tools.Tool, 0, 1+len(p.allTargetTools))
	var actTool tools.Tool = activatePluginsTool{state: p.Restore(nil)}
	if p.cfg.namespaceTools {
		actTool = plugin.MangleToolWithMaxLen(actTool, p.cfg.name, p.cfg.toolNameMaxLen)
	}
	out = append(out, actTool)
	out = append(out, p.allTargetTools...)
	return out
}

// PlanTurn reconstructs visibility from retained results for each model call.
func (p *Engine) PlanTurn(ctx context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	return p.Restore(turn.Messages).Plan(ctx, turn.Tools, turn.Resolver)
}

// Plan filters a turn's tools and resolver and builds activation anchors for
// this snapshot. A custom activation tool can share the same State.
func (state State) Plan(ctx context.Context, available []tools.Tool, resolver tools.Resolver) (plugin.TurnPlan, error) {
	if state.engine == nil {
		return plugin.TurnPlan{}, errors.New("activator: missing engine")
	}
	if state.engine.err != nil {
		return plugin.TurnPlan{}, state.engine.err
	}
	if len(state.engine.targets) == 0 {
		return plugin.TurnPlan{Tools: available, Resolver: resolver}, nil
	}
	visible := state.filterTools(available)
	resolvedTools, dynamicNames, err := state.collectActivatedResolverTools(ctx, visible)
	if err != nil {
		return plugin.TurnPlan{}, err
	}
	visible = append(visible, resolvedTools...)
	return plugin.TurnPlan{
		Tools:    visible,
		Resolver: state.wrapResolver(resolver),
		Anchors:  state.toolAnchors(visible, dynamicNames),
	}, nil
}

func (p *Engine) resolveTargetTools(ctx context.Context, target compiledTarget) ([]tools.Tool, []string, error) {
	names := slices.Clone(target.toolNames)
	if target.resolver == nil {
		return nil, names, nil
	}
	raw, err := listTargetResolver(ctx, target.resolver)
	if err != nil {
		return nil, nil, err
	}
	wrapped := make([]tools.Tool, 0, len(raw))
	for _, t := range raw {
		if t == nil {
			continue
		}
		scoped := p.prepareTargetTool(t, target.id)
		wireName := strings.TrimSpace(scoped.Spec().Name)
		if wireName == "" || wireName == p.WireToolName() {
			continue
		}
		wrapped = append(wrapped, scoped)
		if !slices.Contains(names, wireName) {
			names = append(names, wireName)
		}
	}
	return wrapped, names, nil
}

func listTargetResolver(ctx context.Context, r tools.Resolver) ([]tools.Tool, error) {
	if dyn, ok := r.(tools.DynamicResolver); ok {
		return dyn.ListTurn(ctx)
	}
	return r.List(ctx)
}

func (p *Engine) resolveIdentifier(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if _, ok := p.targetByID[trimmed]; ok {
		return trimmed, true
	}
	lower := strings.ToLower(trimmed)
	if id, ok := p.targetIDByLower[lower]; ok {
		return id, true
	}
	if matches := p.targetsByLowerName[lower]; len(matches) == 1 {
		return matches[0], true
	}
	if matches := p.targetsByTool[trimmed]; len(matches) == 1 {
		return matches[0], true
	}
	return "", false
}
