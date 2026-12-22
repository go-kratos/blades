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
	DefaultToolName   = "activate_tools"

	PluginName            = DefaultPluginName
	ToolActivateToolsName = DefaultToolName
)

type Entry struct {
	ID           string
	Name         string
	Description  string
	Instructions string
	Tools        []tools.Tool

	sourcePlugin plugin.Plugin
}

func FromTools(toolList ...tools.Tool) []Entry {
	entries := make([]Entry, 0, len(toolList))
	for _, t := range toolList {
		if t == nil {
			continue
		}
		spec := t.Spec()
		entries = append(entries, Entry{
			ID:          spec.Name,
			Name:        spec.Name,
			Description: spec.Description,
			Tools:       []tools.Tool{t},
		})
	}
	return entries
}

func EntryFromPlugin(p plugin.Plugin, description string) Entry {
	if p == nil {
		return Entry{Description: description}
	}
	return Entry{
		ID:           p.Name(),
		Name:         p.Name(),
		Description:  description,
		Tools:        plugin.CollectTools([]plugin.Plugin{p}),
		sourcePlugin: p,
	}
}

type Option func(*config)

type config struct {
	name               string
	toolName           string
	systemInstruction  string
	customInstruction  bool
	anchorInstructions bool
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
	rawEntries         []Entry
	entries            []compiledEntry
	entryByID          map[string]compiledEntry
	entryIDByLower     map[string]string
	entriesByLowerName map[string][]string
	entriesByTool      map[string][]string
	gatedToolOwner     map[string]string
	allEntryTools      []tools.Tool
	instruction        string
	catalogXML         string
	policy             policy.Policy
	hook               hook.Hook
	err                error
}

type compiledEntry struct {
	Entry
	toolNames []string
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

func NewPlugin(entries []Entry, opts ...Option) *Plugin {
	return New(entries, opts...)
}

func defaultConfig() config {
	return config{
		name:           DefaultPluginName,
		toolName:       DefaultToolName,
		toolNameMaxLen: plugin.DefaultToolNameMaxLength,
	}
}

func New(entries []Entry, opts ...Option) *Plugin {
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	return compilePlugin(entries, cfg)
}

func compilePlugin(entries []Entry, cfg config) *Plugin {
	cfg.name = strings.TrimSpace(cfg.name)
	cfg.toolName = strings.TrimSpace(cfg.toolName)
	p := &Plugin{
		Base:               plugin.NewBase(cfg.name),
		cfg:                cfg,
		rawEntries:         slices.Clone(entries),
		entryByID:          make(map[string]compiledEntry, len(entries)),
		entryIDByLower:     make(map[string]string, len(entries)),
		entriesByLowerName: make(map[string][]string, len(entries)),
		entriesByTool:      make(map[string][]string),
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

	var (
		subPlugins []plugin.Plugin
		xmlEntries []Entry
	)
	for _, raw := range entries {
		hydrated, sub, err := hydrateSourcePlugin(raw)
		if err != nil {
			p.err = err
			return p
		}
		if sub != nil {
			subPlugins = append(subPlugins, sub)
		}
		ce, err := p.registerEntry(hydrated)
		if err != nil {
			p.err = err
			return p
		}
		xmlEntries = append(xmlEntries, ce.Entry)
	}

	if len(p.entries) > 0 {
		p.instruction = resolveSystemInstruction(p.cfg)
		p.catalogXML = FormatEntriesAsXMLWithTool(xmlEntries, p.cfg.toolName)
	}
	p.policy = plugin.CollectPolicy(nil, subPlugins)
	p.hook = plugin.ChainHooks(plugin.CollectHooks(nil, subPlugins)...)
	return p
}

func hydrateSourcePlugin(raw Entry) (Entry, plugin.Plugin, error) {
	if raw.sourcePlugin == nil {
		return raw, nil, nil
	}
	if v, ok := raw.sourcePlugin.(plugin.Validator); ok {
		if err := v.Validate(); err != nil {
			return Entry{}, nil, err
		}
	}
	if raw.Instructions != "" {
		return raw, raw.sourcePlugin, nil
	}
	prompts := plugin.CollectPrompts([]plugin.Plugin{raw.sourcePlugin})
	if len(prompts) == 0 {
		return raw, raw.sourcePlugin, nil
	}
	parts, err := prompts[0].Build(context.Background())
	if err != nil {
		return Entry{}, nil, err
	}
	inst, err := prompt.JoinText(parts)
	if err != nil {
		return Entry{}, nil, err
	}
	raw.Instructions = inst
	return raw, raw.sourcePlugin, nil
}

func (p *Plugin) registerEntry(raw Entry) (compiledEntry, error) {
	id := strings.TrimSpace(raw.ID)
	if id == "" {
		return compiledEntry{}, errors.New("activator: entry ID must not be empty")
	}
	if strings.EqualFold(id, p.cfg.toolName) {
		return compiledEntry{}, fmt.Errorf("activator: entry ID %q conflicts with %s", id, p.cfg.toolName)
	}
	lowerID := strings.ToLower(id)
	if existingID, exists := p.entryIDByLower[lowerID]; exists {
		return compiledEntry{}, duplicateEntryIDError(id, existingID)
	}

	raw.ID = id
	if strings.TrimSpace(raw.Name) == "" {
		raw.Name = id
	}

	cleanTools, toolNames, err := p.registerEntryTools(id, raw.Tools)
	if err != nil {
		return compiledEntry{}, err
	}
	raw.Tools = cleanTools

	ce := compiledEntry{Entry: raw, toolNames: toolNames}
	p.entries = append(p.entries, ce)
	p.entryByID[id] = ce
	p.entryIDByLower[lowerID] = id
	if lowerName := strings.ToLower(strings.TrimSpace(raw.Name)); lowerName != "" {
		if !slices.Contains(p.entriesByLowerName[lowerName], id) {
			p.entriesByLowerName[lowerName] = append(p.entriesByLowerName[lowerName], id)
		}
	}
	p.allEntryTools = append(p.allEntryTools, cleanTools...)
	return ce, nil
}

func duplicateEntryIDError(id, existingID string) error {
	if id == existingID {
		return fmt.Errorf("activator: duplicate entry ID %q", id)
	}
	return fmt.Errorf("activator: duplicate entry ID %q (conflicts with %q)", id, existingID)
}

func (p *Plugin) registerEntryTools(id string, rawTools []tools.Tool) ([]tools.Tool, []string, error) {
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
			return nil, nil, fmt.Errorf("activator: entry %q contains a tool with empty Name", id)
		}
		scopedTool := p.prepareEntryTool(t, id)
		specName := strings.TrimSpace(scopedTool.Spec().Name)
		if specName == wireActTool {
			return nil, nil, fmt.Errorf("activator: entry %q tool %q conflicts with %s", id, specName, wireActTool)
		}
		if owner, taken := p.gatedToolOwner[specName]; taken && owner != id {
			return nil, nil, fmt.Errorf("activator: tool %q is claimed by both %q and %q", specName, owner, id)
		}
		p.gatedToolOwner[specName] = id
		cleanTools = append(cleanTools, scopedTool)
		if !slices.Contains(toolNames, specName) {
			toolNames = append(toolNames, specName)
			p.entriesByTool[specName] = append(p.entriesByTool[specName], id)
		}
		if origName != specName && !slices.Contains(p.entriesByTool[origName], id) {
			p.entriesByTool[origName] = append(p.entriesByTool[origName], id)
		}
	}
	if len(cleanTools) == 0 {
		return nil, nil, fmt.Errorf("activator: entry %q must declare at least one tool", id)
	}
	return cleanTools, toolNames, nil
}

func (p *Plugin) prepareEntryTool(t tools.Tool, entryID string) tools.Tool {
	if p.cfg.namespaceTools {
		return plugin.MangleToolWithMaxLen(t, entryID, p.cfg.toolNameMaxLen)
	}
	return plugin.TagTool(t, entryID)
}

func resolveSystemInstruction(cfg config) string {
	if cfg.customInstruction {
		return strings.TrimSpace(cfg.systemInstruction)
	}
	return defaultSystemInstruction(cfg.toolName)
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
	if p.cfg.namespaceTools == ns {
		return p
	}
	nextCfg := p.cfg
	nextCfg.namespaceTools = ns
	return compilePlugin(p.rawEntries, nextCfg)
}

func (p *Plugin) Validate() error { return p.err }

func (p *Plugin) Policy() policy.Policy { return p.policy }

func (p *Plugin) Hook() hook.Hook { return p.hook }

func (p *Plugin) NewRun(ctx context.Context) (plugin.Plugin, error) {
	if p.err != nil {
		return nil, p.err
	}
	if !hasRunnerEntry(p.rawEntries) {
		return p, nil
	}
	runEntries := make([]Entry, len(p.rawEntries))
	for i, raw := range p.rawEntries {
		entry, err := startEntryRun(ctx, raw)
		if err != nil {
			return nil, err
		}
		runEntries[i] = entry
	}
	compiled := compilePlugin(runEntries, p.cfg)
	if compiled.err != nil {
		return nil, compiled.err
	}
	return compiled, nil
}

func hasRunnerEntry(entries []Entry) bool {
	for _, raw := range entries {
		if _, ok := raw.sourcePlugin.(plugin.Runner); ok {
			return true
		}
	}
	return false
}

func startEntryRun(ctx context.Context, raw Entry) (Entry, error) {
	r, ok := raw.sourcePlugin.(plugin.Runner)
	if !ok {
		return raw, nil
	}
	inst, err := r.NewRun(ctx)
	if err != nil {
		return Entry{}, err
	}
	rebuilt := EntryFromPlugin(inst, raw.Description)
	rebuilt.ID = raw.ID
	rebuilt.Name = raw.Name
	if raw.Instructions != "" {
		rebuilt.Instructions = raw.Instructions
	}
	return rebuilt, nil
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
	combined := append(slices.Clone(p.rawEntries), o.rawEntries...)
	merged := compilePlugin(combined, mergedCfg)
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
	if len(p.entries) == 0 {
		return nil
	}
	out := make([]tools.Tool, 0, 1+len(p.allEntryTools))
	var actTool tools.Tool = activateToolsTool{plugin: p}
	if p.cfg.namespaceTools {
		actTool = plugin.MangleToolWithMaxLen(actTool, p.Name(), p.cfg.toolNameMaxLen)
	}
	out = append(out, actTool)
	out = append(out, p.allEntryTools...)
	return out
}

func (p *Plugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	if len(p.entries) == 0 {
		return plugin.TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	state := p.stateFromMessages(turn.Messages)
	visible := state.filterTools(turn.Tools)
	return plugin.TurnPlan{
		Tools:    visible,
		Resolver: state.wrapResolver(turn.Resolver),
		Anchors:  state.toolAnchors(visible),
	}, nil
}

func (p *Plugin) resolveIdentifier(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if _, ok := p.entryByID[trimmed]; ok {
		return trimmed, true
	}
	lower := strings.ToLower(trimmed)
	if id, ok := p.entryIDByLower[lower]; ok {
		return id, true
	}
	if matches := p.entriesByLowerName[lower]; len(matches) == 1 {
		return matches[0], true
	}
	if matches := p.entriesByTool[trimmed]; len(matches) == 1 {
		return matches[0], true
	}
	return "", false
}

type activationAnchor struct {
	entryID    string
	toolCallID string
}

type activationState struct {
	plugin    *Plugin
	activated map[string]struct{}
	order     []activationAnchor
}

type activateToolsOutput struct {
	Activated     []activatedEntryInfo `json:"activated"`
	AlreadyActive []string             `json:"already_active,omitempty"`
	NotFound      []string             `json:"not_found,omitempty"`
}

type activatedEntryInfo struct {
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
			for _, id := range p.restorableEntries(res.Parts) {
				if _, exists := st.activated[id]; exists {
					continue
				}
				st.activated[id] = struct{}{}
				if res.ID != "" {
					st.order = append(st.order, activationAnchor{
						entryID:    id,
						toolCallID: res.ID,
					})
				}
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

func (p *Plugin) restorableEntries(parts []content.Part) []string {
	var ids []string
	for _, part := range parts {
		txt, ok := part.(content.Text)
		if !ok {
			continue
		}
		var out activateToolsOutput
		if err := json.Unmarshal([]byte(txt.Text), &out); err != nil {
			continue
		}
		for _, item := range out.Activated {
			entry, exists := p.entryByID[item.ID]
			if !exists {
				continue
			}
			ids = append(ids, entry.ID)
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
		if _, isAct := plugin.UnwrapTool(t).(activateToolsTool); isAct {
			rewritten := plugin.RewriteInnerTool(t, func(inner tools.Tool) tools.Tool {
				actTool := inner.(activateToolsTool)
				actTool.state = s
				return actTool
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

func (s activationState) toolAnchors(visibleTools []tools.Tool) model.ToolAnchors {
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
		entry, ok := s.plugin.entryByID[act.entryID]
		if !ok {
			continue
		}
		var unlocked []string
		for _, name := range entry.toolNames {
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
		if s.plugin.cfg.anchorInstructions && strings.TrimSpace(entry.Instructions) != "" {
			groups[idx].instructions = append(groups[idx].instructions, strings.TrimSpace(entry.Instructions))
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
	if inner == nil {
		inner = noopResolver{}
	}
	base := activatorResolver{state: s, inner: inner}
	if dyn, ok := inner.(tools.DynamicResolver); ok {
		return dynamicActivatorResolver{activatorResolver: base, dynamic: dyn}
	}
	return base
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
	if owner, gated := r.state.plugin.lookupGatedOwner(name); gated {
		if _, active := r.state.activated[owner]; !active {
			return nil, &tools.ErrResolveFeedback{
				Message: fmt.Sprintf(
					"tool %q is not active yet; call %s with identifier %q first, then invoke %q in the next turn",
					name,
					r.state.plugin.ToolName(),
					owner,
					name,
				),
			}
		}
	}
	return r.inner.Resolve(ctx, name)
}

func (p *Plugin) lookupGatedOwner(name string) (string, bool) {
	if owner, gated := p.gatedToolOwner[name]; gated {
		return owner, true
	}
	if !p.cfg.namespaceTools || strings.Contains(name, plugin.ToolNameSeparator) {
		return "", false
	}
	owners := p.entriesByTool[name]
	if len(owners) == 1 {
		return owners[0], true
	}
	return "", false
}

type activateToolsTool struct {
	plugin *Plugin
	state  activationState
}

func (t activateToolsTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        t.plugin.ToolName(),
		Description: "Activate one or more toolkits from <available_tools> so their full tool schemas become callable in subsequent turns.",
		InputSchema: &jsonschema.Schema{
			Type:     "object",
			Required: []string{"identifiers", "reason"},
			Properties: map[string]*jsonschema.Schema{
				"identifiers": {
					Type:        "array",
					Description: "Array of toolkit identifiers from <available_tools> to activate.",
					Items:       &jsonschema.Schema{Type: "string"},
				},
				"reason": {
					Type:        "string",
					Description: "Concise explanation of why these toolkits are needed.",
				},
			},
		},
	}
}

type activateToolsRequest struct {
	Identifiers []string `json:"identifiers"`
	Reason      string   `json:"reason"`
}

func (t activateToolsTool) Handle(_ context.Context, input json.RawMessage) (*tools.Result, error) {
	var req activateToolsRequest
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, fmt.Errorf("invalid %s arguments: %w", t.plugin.ToolName(), err)
	}
	if len(req.Identifiers) == 0 {
		return nil, errors.New("identifiers must contain at least one toolkit identifier")
	}

	out := activateToolsOutput{
		Activated: make([]activatedEntryInfo, 0, len(req.Identifiers)),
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
		entry := t.plugin.entryByID[resolvedID]
		out.Activated = append(out.Activated, activatedEntryInfo{
			ID:           entry.ID,
			Name:         entry.Name,
			Tools:        slices.Clone(entry.toolNames),
			Instructions: entry.Instructions,
		})
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("marshal activate_tools result: %w", err)
	}
	return tools.TextResult(string(encoded)), nil
}
