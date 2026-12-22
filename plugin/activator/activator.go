package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	DefaultPluginName = "activator"
	DefaultToolName   = "activate_plugins"

	PluginName              = DefaultPluginName
	ToolActivatePluginsName = DefaultToolName
)

func PluginFromTool(t tools.Tool) plugin.Plugin {
	if t == nil {
		return nil
	}
	spec := t.Spec()
	return plugin.New(
		spec.Name,
		plugin.WithDescription(spec.Description),
		plugin.WithTools(t),
	)
}

func PluginsFromTools(toolList ...tools.Tool) []plugin.Plugin {
	plugins := make([]plugin.Plugin, 0, len(toolList))
	for _, t := range toolList {
		if p := PluginFromTool(t); p != nil {
			plugins = append(plugins, p)
		}
	}
	return plugins
}

type Option func(*config)

type config struct {
	name               string
	toolName           string
	systemInstruction  string
	customInstruction  bool
	anchorInstructions bool
	inlineTools        bool
	namespaceTools     bool
	toolNameMaxLen     int
}

func WithName(name string) Option {
	return func(c *config) {
		c.name = name
	}
}

func WithToolName(toolName string) Option {
	return func(c *config) {
		c.toolName = toolName
	}
}

func WithSystemInstruction(instruction string) Option {
	return func(c *config) {
		c.systemInstruction = instruction
		c.customInstruction = true
	}
}

// WithAnchorInstructions includes target instructions in tool anchors.
// When InlineTools is also enabled, the result omits instructions only for
// targets that disclose tools. Prompt-only targets keep their instructions.
// Leave this off if the provider may ignore the anchors.
func WithAnchorInstructions(enabled bool) Option {
	return func(c *config) {
		c.anchorInstructions = enabled
	}
}

func WithToolNameMaxLength(maxLen int) Option {
	return func(c *config) {
		if maxLen < 0 {
			maxLen = 0
		}
		c.toolNameMaxLen = maxLen
	}
}

type Plugin struct {
	plugin.Base
	cfg                config
	rawPlugins         []plugin.Plugin
	targets            []compiledTarget
	targetByID         map[string]compiledTarget
	targetIDByLower    map[string]string
	targetsByLowerName map[string][]string
	targetsByTool      map[string][]string
	gatedToolOwner     map[string]string
	allTargetTools     []tools.Tool
	instruction        string
	catalogXML         string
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

var (
	_ plugin.Plugin                    = (*Plugin)(nil)
	_ plugin.Compiler                  = (*Plugin)(nil)
	_ plugin.ToolNameMaxLengthProvider = (*Plugin)(nil)
	_ plugin.Validator                 = (*Plugin)(nil)
	_ plugin.Merger                    = (*Plugin)(nil)
	_ plugin.Runner                    = (*Plugin)(nil)
	_ plugin.PromptProvider            = (*Plugin)(nil)
	_ plugin.ContextProvider           = (*Plugin)(nil)
	_ plugin.ToolProvider              = (*Plugin)(nil)
	_ plugin.PolicyProvider            = (*Plugin)(nil)
	_ plugin.HookProvider              = (*Plugin)(nil)
	_ plugin.TurnPlanner               = (*Plugin)(nil)
)

func NewPlugin(plugins []plugin.Plugin, opts ...Option) *Plugin {
	return New(plugins, opts...)
}

func defaultConfig() config {
	return config{
		name:           DefaultPluginName,
		toolName:       DefaultToolName,
		toolNameMaxLen: plugin.DefaultToolNameMaxLength,
	}
}

func New(plugins []plugin.Plugin, opts ...Option) *Plugin {
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	return compileActivator(plugins, cfg)
}

func compileActivator(plugins []plugin.Plugin, cfg config) *Plugin {
	cfg.name = strings.TrimSpace(cfg.name)
	cfg.toolName = strings.TrimSpace(cfg.toolName)
	p := &Plugin{
		Base:               plugin.NewBase(cfg.name),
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

	if len(p.targets) > 0 {
		wireTool := p.WireToolName()
		p.instruction = resolveSystemInstruction(p.cfg, wireTool)
		p.catalogXML = FormatPluginsAsXMLWithTool(catalogPlugins, wireTool)
	}
	p.policy = plugin.CollectPolicy(nil, catalogPlugins)
	p.hook = plugin.ChainHooks(plugin.CollectHooks(nil, catalogPlugins)...)
	return p
}

func (p *Plugin) registerTargetPlugin(raw plugin.Plugin) (compiledTarget, error) {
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

func (p *Plugin) compileContext() plugin.CompileContext {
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

func (p *Plugin) registerTargetTools(id string, rawTools []tools.Tool) ([]tools.Tool, []string, error) {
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

func (p *Plugin) prepareTargetTool(t tools.Tool, pluginID string) tools.Tool {
	if p.cfg.namespaceTools {
		return plugin.MangleToolWithMaxLen(t, pluginID, p.cfg.toolNameMaxLen)
	}
	return plugin.TagTool(t, pluginID)
}

func resolveSystemInstruction(cfg config, wireToolName string) string {
	if cfg.customInstruction {
		return strings.TrimSpace(cfg.systemInstruction)
	}
	return defaultSystemInstruction(wireToolName)
}

func (p *Plugin) ToolName() string { return p.cfg.toolName }

func (p *Plugin) WireToolName() string {
	if !p.cfg.namespaceTools {
		return p.cfg.toolName
	}
	return plugin.MangleToolNameWithMaxLen(p.cfg.name, p.cfg.toolName, p.cfg.toolNameMaxLen)
}

func (p *Plugin) ToolNameMaxLength() int { return p.cfg.toolNameMaxLen }

func (p *Plugin) Compile(ctx plugin.CompileContext) plugin.Plugin {
	ns := ctx.Enabled(plugin.FeatureToolNamespace)
	inline := ctx.Enabled(model.FeatureInlineTools)
	if p.cfg.namespaceTools == ns && p.cfg.inlineTools == inline {
		return p
	}
	nextCfg := p.cfg
	nextCfg.namespaceTools = ns
	nextCfg.inlineTools = inline
	return compileActivator(p.rawPlugins, nextCfg)
}

func (p *Plugin) Validate() error { return p.err }

func (p *Plugin) Policy() policy.Policy { return p.policy }

func (p *Plugin) Hook() hook.Hook { return p.hook }

func (p *Plugin) NewRun(ctx context.Context) (plugin.Plugin, error) {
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
	compiled := compileActivator(runPlugins, p.cfg)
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

func (p *Plugin) Merge(other plugin.Plugin) (plugin.Plugin, error) {
	o, ok := other.(*Plugin)
	if !ok {
		return nil, fmt.Errorf("activator: cannot merge %T into *activator.Plugin", other)
	}
	if p.err != nil {
		return nil, p.err
	}
	if o.err != nil {
		return nil, o.err
	}
	mergedCfg, err := mergeActivatorConfig(p.Name(), p.cfg, o.cfg)
	if err != nil {
		return nil, err
	}
	combined := append(slices.Clone(p.rawPlugins), o.rawPlugins...)
	merged := compileActivator(combined, mergedCfg)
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

func (p *Plugin) Prompt() prompt.Builder {
	if p.instruction == "" {
		return nil
	}
	return prompt.Text(p.instruction)
}

func (p *Plugin) ContextInjector() plugin.ContextInjector {
	return plugin.FirstUserText(p.catalogXML)
}

func (p *Plugin) Tools() []tools.Tool {
	if len(p.targets) == 0 {
		return nil
	}
	out := make([]tools.Tool, 0, 1+len(p.allTargetTools))
	var actTool tools.Tool = activatePluginsTool{plugin: p}
	if p.cfg.namespaceTools {
		actTool = plugin.MangleToolWithMaxLen(actTool, p.Name(), p.cfg.toolNameMaxLen)
	}
	out = append(out, actTool)
	out = append(out, p.allTargetTools...)
	return out
}

func (p *Plugin) PlanTurn(ctx context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	if len(p.targets) == 0 {
		return plugin.TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	state := p.stateFromMessages(turn.Messages)
	visible := state.filterTools(turn.Tools)
	resolvedTools, dynamicNames, err := state.collectActivatedResolverTools(ctx, visible)
	if err != nil {
		return plugin.TurnPlan{}, err
	}
	visible = append(visible, resolvedTools...)
	return plugin.TurnPlan{
		Tools:    visible,
		Resolver: state.wrapResolver(turn.Resolver),
		Anchors:  state.toolAnchors(visible, dynamicNames),
	}, nil
}

func (p *Plugin) resolveTargetTools(ctx context.Context, target compiledTarget) ([]tools.Tool, []string, error) {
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

func (p *Plugin) resolveIdentifier(raw string) (string, bool) {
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

type activationAnchor struct {
	pluginID   string
	toolCallID string
}

type activationState struct {
	plugin    *Plugin
	activated map[string]struct{}
	order     []activationAnchor
}

type activatePluginsOutput struct {
	Activated     []activatedPluginInfo `json:"activated"`
	AlreadyActive []string              `json:"already_active,omitempty"`
	NotFound      []string              `json:"not_found,omitempty"`
}

type activatedPluginInfo struct {
	ID           string   `json:"id"`
	Name         string   `json:"name,omitempty"`
	Tools        []string `json:"tools"`
	Instructions string   `json:"instructions,omitempty"`
}

func (p *Plugin) stateFromMessages(messages []*model.Message) activationState {
	st := activationState{
		plugin:    p,
		activated: make(map[string]struct{}),
	}
	for _, msg := range messages {
		if msg == nil || msg.Role != model.RoleTool {
			continue
		}
		for _, part := range msg.Parts {
			res, ok := part.(content.ToolResult)
			if !ok || res.IsError || !p.matchesActivateToolName(res.Name) {
				continue
			}
			for _, id := range p.restorablePlugins(res.Parts) {
				if _, exists := st.activated[id]; exists {
					continue
				}
				st.activated[id] = struct{}{}
				// Resolver discovery also needs activation order for ID-less history.
				st.order = append(st.order, activationAnchor{
					pluginID:   id,
					toolCallID: res.ID,
				})
			}
		}
	}
	return st
}

func (p *Plugin) matchesActivateToolName(callName string) bool {
	if !p.cfg.namespaceTools {
		return callName == p.ToolName()
	}
	return plugin.MatchesToolCallNameWithMaxLen(callName, p.Name(), p.ToolName(), p.cfg.toolNameMaxLen)
}

func (p *Plugin) restorablePlugins(parts []content.Part) []string {
	var ids []string
	for _, part := range parts {
		txt, ok := part.(content.Text)
		if !ok {
			continue
		}
		var out activatePluginsOutput
		if err := json.Unmarshal([]byte(txt.Text), &out); err != nil {
			continue
		}
		for _, item := range out.Activated {
			target, exists := p.targetByID[item.ID]
			if !exists {
				continue
			}
			ids = append(ids, target.id)
		}
	}
	return ids
}

func (s activationState) isToolVisible(toolName string) bool {
	if toolName == s.plugin.WireToolName() {
		return true
	}
	owner, gated := s.plugin.gatedToolOwner[toolName]
	if !gated {
		return true
	}
	_, active := s.activated[owner]
	return active
}

func (s activationState) filterTools(allTools []tools.Tool) []tools.Tool {
	visible := make([]tools.Tool, 0, len(allTools))
	for _, t := range allTools {
		if t == nil {
			continue
		}
		if act, ok := plugin.UnwrapTool(t).(activatePluginsTool); ok && act.plugin == s.plugin {
			rewritten := plugin.RewriteInnerTool(t, func(tools.Tool) tools.Tool {
				act.state = s
				return act
			})
			visible = append(visible, rewritten)
			continue
		}
		if s.isToolVisible(t.Spec().Name) {
			visible = append(visible, t)
		}
	}
	return visible
}

func (s activationState) collectActivatedResolverTools(
	ctx context.Context,
	existing []tools.Tool,
) ([]tools.Tool, map[string][]string, error) {
	if len(s.order) == 0 {
		return nil, nil, nil
	}
	seen := make(map[string]struct{}, len(existing))
	for _, t := range existing {
		if t != nil {
			seen[t.Spec().Name] = struct{}{}
		}
	}
	var (
		added        []tools.Tool
		dynamicNames map[string][]string
	)
	for _, act := range s.order {
		target, ok := s.plugin.targetByID[act.pluginID]
		if !ok || target.resolver == nil {
			continue
		}
		resolved, names, err := s.plugin.resolveTargetTools(ctx, target)
		if err != nil {
			return nil, nil, err
		}
		if dynamicNames == nil {
			dynamicNames = make(map[string][]string)
		}
		dynamicNames[target.id] = names
		for _, t := range resolved {
			wire := t.Spec().Name
			if _, dup := seen[wire]; dup {
				continue
			}
			seen[wire] = struct{}{}
			added = append(added, t)
		}
	}
	return added, dynamicNames, nil
}

func (s activationState) toolAnchors(visibleTools []tools.Tool, dynamicNames map[string][]string) model.ToolAnchors {
	if len(s.order) == 0 || len(visibleTools) == 0 {
		return model.ToolAnchors{}
	}
	visibleSet := make(map[string]struct{}, len(visibleTools))
	for _, t := range visibleTools {
		if t != nil {
			visibleSet[t.Spec().Name] = struct{}{}
		}
	}

	type groupedAnchor struct {
		callID       string
		toolNames    []string
		instructions []string
	}
	var (
		groups      []groupedAnchor
		groupIdxMap = make(map[string]int)
		claimedTool = make(map[string]struct{})
	)
	for _, act := range s.order {
		if act.toolCallID == "" {
			continue
		}
		target, ok := s.plugin.targetByID[act.pluginID]
		if !ok {
			continue
		}
		candidateNames := target.toolNames
		if dynNames, hasDyn := dynamicNames[target.id]; hasDyn {
			candidateNames = dynNames
		}
		var unlocked []string
		for _, name := range candidateNames {
			if _, inVisible := visibleSet[name]; !inVisible {
				continue
			}
			if _, claimed := claimedTool[name]; claimed {
				continue
			}
			claimedTool[name] = struct{}{}
			unlocked = append(unlocked, name)
		}
		if len(unlocked) == 0 {
			continue
		}
		idx, exists := groupIdxMap[act.toolCallID]
		if !exists {
			idx = len(groups)
			groupIdxMap[act.toolCallID] = idx
			groups = append(groups, groupedAnchor{callID: act.toolCallID})
		}
		groups[idx].toolNames = append(groups[idx].toolNames, unlocked...)
		if s.plugin.cfg.anchorInstructions && target.instructions != "" {
			groups[idx].instructions = append(groups[idx].instructions, target.instructions)
		}
	}

	anchors := make([]model.ToolAnchor, 0, len(groups))
	for _, g := range groups {
		anchors = append(anchors, model.ToolAnchor{
			AfterToolCallID: g.callID,
			ToolNames:       g.toolNames,
			Instructions:    strings.Join(g.instructions, "\n\n"),
		})
	}
	return model.ToolAnchors{Anchors: anchors}
}

type noopResolver struct{}

func (noopResolver) List(context.Context) ([]tools.Tool, error)          { return nil, nil }
func (noopResolver) Resolve(context.Context, string) (tools.Tool, error) { return nil, nil }

func (s activationState) wrapResolver(inner tools.Resolver) tools.Resolver {
	activeResolvers := s.collectActiveTargetResolvers()
	combinedInner := plugin.ChainResolvers(append(activeResolvers, inner)...)
	if combinedInner == nil {
		combinedInner = noopResolver{}
	}
	base := activatorResolver{state: s, inner: combinedInner}
	if dyn, ok := combinedInner.(tools.DynamicResolver); ok {
		return dynamicActivatorResolver{activatorResolver: base, dynamic: dyn}
	}
	return base
}

func (s activationState) collectActiveTargetResolvers() []tools.Resolver {
	if len(s.order) == 0 {
		return nil
	}
	var activePlugins []plugin.Plugin
	for _, act := range s.order {
		target, ok := s.plugin.targetByID[act.pluginID]
		if !ok || target.resolver == nil {
			continue
		}
		src := target.source
		if s.plugin.cfg.namespaceTools {
			compiled, err := plugin.CompileWithContext(s.plugin.compileContext(), []plugin.Plugin{src})
			if err == nil && len(compiled) == 1 {
				src = compiled[0]
			}
		}
		activePlugins = append(activePlugins, src)
	}
	if len(activePlugins) == 0 {
		return nil
	}
	return []tools.Resolver{plugin.CollectResolver(nil, activePlugins)}
}

type activatorResolver struct {
	state activationState
	inner tools.Resolver
}

type dynamicActivatorResolver struct {
	activatorResolver
	dynamic tools.DynamicResolver
}

func (r activatorResolver) List(ctx context.Context) ([]tools.Tool, error) {
	ts, err := r.inner.List(ctx)
	if err != nil {
		return nil, err
	}
	return r.state.filterTools(ts), nil
}

func (r dynamicActivatorResolver) ListTurn(ctx context.Context) ([]tools.Tool, error) {
	ts, err := r.dynamic.ListTurn(ctx)
	if err != nil {
		return nil, err
	}
	return r.state.filterTools(ts), nil
}

func (r activatorResolver) Resolve(ctx context.Context, name string) (tools.Tool, error) {
	if inactive := r.state.lookupInactiveOwners(name); len(inactive) > 0 {
		return nil, r.state.inactiveFeedbackError(name, inactive)
	}
	return r.inner.Resolve(ctx, name)
}

func (s activationState) lookupInactiveOwners(name string) []string {
	if owner, gated := s.plugin.gatedToolOwner[name]; gated {
		if _, active := s.activated[owner]; !active {
			return []string{owner}
		}
		return nil
	}
	if !s.plugin.cfg.namespaceTools || strings.Contains(name, plugin.ToolNameSeparator) {
		return nil
	}
	owners := s.plugin.targetsByTool[name]
	if len(owners) == 0 {
		return nil
	}
	var inactive []string
	for _, owner := range owners {
		if _, active := s.activated[owner]; active {
			return nil
		}
		inactive = append(inactive, owner)
	}
	return inactive
}

func (s activationState) inactiveFeedbackError(name string, owners []string) error {
	wireTool := s.plugin.WireToolName()
	if len(owners) == 1 {
		return &tools.ErrResolveFeedback{
			Message: fmt.Sprintf(
				"tool %q belongs to inactive plugin %q; call %s with identifier %q first, then invoke %q in the next turn",
				name,
				owners[0],
				wireTool,
				owners[0],
				name,
			),
		}
	}
	return &tools.ErrResolveFeedback{
		Message: fmt.Sprintf(
			"tool %q belongs to inactive plugins (%s); call %s with the desired plugin identifier first, then invoke the tool in the next turn",
			name,
			strings.Join(owners, ", "),
			wireTool,
		),
	}
}

type activatePluginsTool struct {
	plugin *Plugin
	state  activationState
}

func (t activatePluginsTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        t.plugin.ToolName(),
		Description: "Activate one or more plugins from <available_plugins> to load instructions, tools, or both for the next turn.",
		InputSchema: &jsonschema.Schema{
			Type:     "object",
			Required: []string{"identifiers", "reason"},
			Properties: map[string]*jsonschema.Schema{
				"identifiers": {
					Type:        "array",
					Description: "Array of plugin identifiers from <available_plugins> to activate.",
					Items:       &jsonschema.Schema{Type: "string"},
				},
				"reason": {
					Type:        "string",
					Description: "Concise explanation of why these plugins are needed.",
				},
			},
		},
	}
}

type activatePluginsRequest struct {
	Identifiers []string `json:"identifiers"`
	Reason      string   `json:"reason"`
}

func (t activatePluginsTool) Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	var req activatePluginsRequest
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, fmt.Errorf("invalid %s arguments: %w", t.plugin.WireToolName(), err)
	}
	if len(req.Identifiers) == 0 {
		return nil, errors.New("identifiers must contain at least one plugin identifier")
	}

	out := activatePluginsOutput{
		Activated: make([]activatedPluginInfo, 0, len(req.Identifiers)),
	}
	seenResolved := make(map[string]struct{}, len(req.Identifiers))
	for _, rawID := range req.Identifiers {
		resolvedID, ok := t.plugin.resolveIdentifier(rawID)
		if !ok {
			trimmed := strings.TrimSpace(rawID)
			if trimmed != "" && !slices.Contains(out.NotFound, trimmed) {
				out.NotFound = append(out.NotFound, trimmed)
			}
			continue
		}
		if _, dup := seenResolved[resolvedID]; dup {
			continue
		}
		seenResolved[resolvedID] = struct{}{}

		if _, active := t.state.activated[resolvedID]; active {
			out.AlreadyActive = append(out.AlreadyActive, resolvedID)
			continue
		}
		target := t.plugin.targetByID[resolvedID]
		_, discoveredNames, err := t.plugin.resolveTargetTools(ctx, target)
		if err != nil {
			return nil, fmt.Errorf("activate plugin %q: %w", target.id, err)
		}
		if len(discoveredNames) == 0 {
			discoveredNames = []string{}
		}
		instructions := target.instructions
		if len(discoveredNames) > 0 && t.plugin.cfg.anchorInstructions && t.plugin.cfg.inlineTools {
			instructions = ""
		}
		out.Activated = append(out.Activated, activatedPluginInfo{
			ID:           target.id,
			Name:         target.displayName,
			Tools:        discoveredNames,
			Instructions: instructions,
		})
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("marshal %s result: %w", t.plugin.WireToolName(), err)
	}
	return tools.TextResult(string(encoded)), nil
}
