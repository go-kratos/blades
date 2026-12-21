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
	// DefaultPluginName is the default identifier of the on-demand tool activator plugin.
	DefaultPluginName = "activator"
	// DefaultToolName is the default bootstrap tool name used to activate entries from <available_tools>.
	DefaultToolName = "activate_tools"

	// PluginName aliases DefaultPluginName.
	PluginName = DefaultPluginName
	// ToolActivateToolsName aliases DefaultToolName.
	ToolActivateToolsName = DefaultToolName
)

// Entry describes one on-demand discoverable toolkit, connector, or tool group.
type Entry struct {
	// ID is the unique identifier listed in <available_tools> (for example "github").
	ID string
	// Name is the optional human-readable display title (defaults to ID).
	Name string
	// Description summarizes the toolkit's purpose in <available_tools>.
	Description string
	// Instructions provides optional usage rules returned when the entry is activated.
	Instructions string
	// Tools lists the concrete tools unlocked when this Entry is activated.
	Tools []tools.Tool

	// Optional embedded plugin capabilities preserved by EntryFromPlugin.
	sourcePlugin plugin.Plugin
}

// FromTools converts standalone tools into individual on-demand Entries keyed by tool name.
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

// EntryFromPlugin wraps an existing plugin.Plugin (its tools, prompt instructions,
// schedule scope, policy, and hooks) as a single on-demand Entry.
func EntryFromPlugin(p plugin.Plugin, description string) Entry {
	if p == nil {
		return Entry{Description: description}
	}
	var entryTools []tools.Tool
	if tp, ok := p.(plugin.ToolProvider); ok {
		for _, t := range tp.Tools() {
			if t != nil {
				entryTools = append(entryTools, tools.DefaultScheduleScope(t, p.Name()))
			}
		}
	}
	return Entry{
		ID:           p.Name(),
		Name:         p.Name(),
		Description:  description,
		Tools:        entryTools,
		sourcePlugin: p,
	}
}

// Option customizes an activator Plugin.
type Option func(*config)

type config struct {
	name               string
	toolName           string
	systemInstruction  string
	customInstruction  bool
	anchorInstructions bool
}

// WithName overrides the plugin's Name() (defaults to DefaultPluginName, "activator").
// Setting distinct names allows registering multiple independent activators on one Agent.
func WithName(name string) Option {
	return func(c *config) {
		c.name = name
	}
}

// WithToolName overrides the bootstrap activation tool name (defaults to DefaultToolName, "activate_tools").
func WithToolName(toolName string) Option {
	return func(c *config) {
		c.toolName = toolName
	}
}

// WithSystemInstruction overrides the default system instruction prepended ahead of <available_tools>.
func WithSystemInstruction(instruction string) Option {
	return func(c *config) {
		c.systemInstruction = instruction
		c.customInstruction = true
	}
}

// WithAnchorInstructions controls whether Entry.Instructions are also attached
// to model.ToolAnchor.Instructions for inline tool anchoring providers.
// Defaults to false because activate_tools already returns Entry.Instructions
// inside its ToolResult payload across all providers.
func WithAnchorInstructions(enabled bool) Option {
	return func(c *config) {
		c.anchorInstructions = enabled
	}
}

// Plugin implements LobeHub-style on-demand tool discovery and activation.
type Plugin struct {
	plugin.Base
	cfg            config
	rawEntries     []Entry
	entries        []compiledEntry
	entryByID      map[string]compiledEntry
	entryByLower   map[string]string
	entriesByTool  map[string][]string
	gatedToolOwner map[string]string
	allEntryTools  []tools.Tool
	instruction    string
	policy         policy.Policy
	hook           hook.Hook
	err            error
}

type compiledEntry struct {
	Entry
	toolNames []string
}

var (
	_ plugin.Plugin         = (*Plugin)(nil)
	_ plugin.Validator      = (*Plugin)(nil)
	_ plugin.Merger         = (*Plugin)(nil)
	_ plugin.Runner         = (*Plugin)(nil)
	_ plugin.PromptProvider = (*Plugin)(nil)
	_ plugin.ToolProvider   = (*Plugin)(nil)
	_ plugin.PolicyProvider = (*Plugin)(nil)
	_ plugin.HookProvider   = (*Plugin)(nil)
	_ plugin.TurnPlanner    = (*Plugin)(nil)
)

// NewPlugin creates an on-demand activator plugin with optional customization.
func NewPlugin(entries []Entry, opts ...Option) *Plugin {
	return New(entries, opts...)
}

func defaultConfig() config {
	return config{
		name:     DefaultPluginName,
		toolName: DefaultToolName,
	}
}

// New creates an on-demand activator plugin with custom options.
func New(entries []Entry, opts ...Option) *Plugin {
	cfg := defaultConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return compilePlugin(entries, cfg)
}

func compilePlugin(entries []Entry, cfg config) *Plugin {
	p := &Plugin{
		Base:           plugin.NewBase(DefaultPluginName),
		cfg:            cfg,
		rawEntries:     slices.Clone(entries),
		entryByID:      make(map[string]compiledEntry, len(entries)),
		entryByLower:   make(map[string]string, len(entries)*2),
		entriesByTool:  make(map[string][]string),
		gatedToolOwner: make(map[string]string),
	}

	p.cfg.name = strings.TrimSpace(cfg.name)
	if p.cfg.name == "" {
		p.SetName("")
		p.err = errors.New("activator: plugin name must not be empty")
		return p
	}
	p.SetName(p.cfg.name)
	p.cfg.toolName = strings.TrimSpace(cfg.toolName)
	if p.cfg.toolName == "" {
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
		p.instruction = buildSystemInstruction(p.cfg, xmlEntries)
	}
	if len(subPlugins) > 0 {
		p.policy = plugin.CollectPolicy(nil, subPlugins)
		p.hook = plugin.ChainHooks(plugin.CollectHooks(nil, subPlugins)...)
	}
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
	pp, ok := raw.sourcePlugin.(plugin.PromptProvider)
	if !ok || pp.Prompt() == nil {
		return raw, raw.sourcePlugin, nil
	}
	parts, err := pp.Prompt().Build(context.Background())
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
	if id == p.cfg.toolName {
		return compiledEntry{}, fmt.Errorf("activator: entry ID %q conflicts with %s", id, p.cfg.toolName)
	}
	if _, exists := p.entryByID[id]; exists {
		return compiledEntry{}, fmt.Errorf("activator: duplicate entry ID %q", id)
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
	p.entryByLower[strings.ToLower(id)] = id
	if lowerName := strings.ToLower(strings.TrimSpace(raw.Name)); lowerName != "" {
		if _, exists := p.entryByLower[lowerName]; !exists {
			p.entryByLower[lowerName] = id
		}
	}
	p.allEntryTools = append(p.allEntryTools, cleanTools...)
	return ce, nil
}

func (p *Plugin) registerEntryTools(id string, rawTools []tools.Tool) ([]tools.Tool, []string, error) {
	var (
		cleanTools []tools.Tool
		toolNames  []string
	)
	for _, t := range rawTools {
		if t == nil {
			continue
		}
		specName := strings.TrimSpace(t.Spec().Name)
		if specName == "" {
			return nil, nil, fmt.Errorf("activator: entry %q contains a tool with empty Name", id)
		}
		if specName == p.cfg.toolName {
			return nil, nil, fmt.Errorf("activator: entry %q tool %q conflicts with %s", id, specName, p.cfg.toolName)
		}
		if owner, taken := p.gatedToolOwner[specName]; taken && owner != id {
			return nil, nil, fmt.Errorf("activator: tool %q is claimed by both %q and %q", specName, owner, id)
		}
		scopedTool := tools.DefaultScheduleScope(t, id)
		p.gatedToolOwner[specName] = id
		cleanTools = append(cleanTools, scopedTool)
		if !slices.Contains(toolNames, specName) {
			toolNames = append(toolNames, specName)
			p.entriesByTool[specName] = append(p.entriesByTool[specName], id)
		}
	}
	if len(cleanTools) == 0 {
		return nil, nil, fmt.Errorf("activator: entry %q must declare at least one tool", id)
	}
	return cleanTools, toolNames, nil
}

func buildSystemInstruction(cfg config, entries []Entry) string {
	catalog := FormatEntriesAsXMLWithTool(entries, cfg.toolName)
	inst := defaultSystemInstruction(cfg.toolName)
	if cfg.customInstruction {
		inst = strings.TrimSpace(cfg.systemInstruction)
	}
	if inst == "" {
		return catalog
	}
	return inst + "\n\n" + catalog
}

// Name returns the configured plugin identifier (defaults to DefaultPluginName, "activator").
func (p *Plugin) Name() string {
	if p == nil {
		return DefaultPluginName
	}
	return p.Base.Name()
}

// ToolName returns the configured activation tool name (defaults to DefaultToolName, "activate_tools").
func (p *Plugin) ToolName() string {
	if p == nil || p.cfg.toolName == "" {
		return DefaultToolName
	}
	return p.cfg.toolName
}

// Validate returns any configuration error detected when compiling entries.
func (p *Plugin) Validate() error {
	if p == nil {
		return nil
	}
	return p.err
}

// NewRun isolates any wrapped stateful sourcePlugins implementing plugin.Runner.
func (p *Plugin) NewRun(ctx context.Context) (plugin.Plugin, error) {
	if p == nil {
		return p, nil
	}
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

// Merge combines two activator.Plugin registrations (such as base + Fork).
func (p *Plugin) Merge(other plugin.Plugin) (plugin.Plugin, error) {
	o, ok := other.(*Plugin)
	if !ok {
		return nil, fmt.Errorf("activator: cannot merge %T into *activator.Plugin", other)
	}
	var (
		combined []Entry
		cfg      = defaultConfig()
	)
	if p != nil {
		if p.err != nil {
			return nil, p.err
		}
		cfg = p.cfg
		combined = append(combined, slices.Clone(p.rawEntries)...)
	}
	if o != nil {
		if o.err != nil {
			return nil, o.err
		}
		if p != nil && o.ToolName() != p.ToolName() {
			return nil, fmt.Errorf("activator: cannot merge plugins %q with conflicting tool names %q and %q", p.Name(), p.ToolName(), o.ToolName())
		}
		combined = append(combined, o.rawEntries...)
	}
	merged := compilePlugin(combined, cfg)
	if merged.err != nil {
		return nil, merged.err
	}
	return merged, nil
}

// Prompt returns the static system prompt containing activator guidelines and <available_tools>.
func (p *Plugin) Prompt() prompt.Builder {
	if p == nil || p.instruction == "" {
		return nil
	}
	return prompt.Text(p.instruction)
}

// Tools returns activate_tools followed by all managed on-demand tools (which
// PlanTurn hides until their owning Entry has been activated).
func (p *Plugin) Tools() []tools.Tool {
	if p == nil || len(p.entries) == 0 {
		return nil
	}
	out := make([]tools.Tool, 0, 1+len(p.allEntryTools))
	out = append(out, activateToolsTool{plugin: p})
	out = append(out, p.allEntryTools...)
	return out
}

// Policy returns the combined policy of any wrapped plugins.
func (p *Plugin) Policy() policy.Policy {
	if p == nil {
		return nil
	}
	return p.policy
}

// Hook returns the combined lifecycle hook of any wrapped plugins.
func (p *Plugin) Hook() hook.Hook {
	if p == nil {
		return nil
	}
	return p.hook
}

// PlanTurn derives the active entries from visible messages, filters unactivated
// tools, wraps the turn resolver with actionable ErrResolveFeedback, and emits
// inline ToolAnchors pointing at each activating activate_tools ToolResult.
func (p *Plugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	if p == nil || len(p.entries) == 0 {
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
	if id, ok := p.entryByLower[strings.ToLower(trimmed)]; ok {
		return id, true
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
	if p == nil || len(p.entries) == 0 {
		return st
	}
	for _, msg := range messages {
		if msg == nil || msg.Role != model.RoleTool {
			continue
		}
		for _, part := range msg.Parts {
			res, ok := part.(content.ToolResult)
			if !ok || res.IsError || res.Name != p.ToolName() {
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
			if !exists || !slices.Equal(item.Tools, entry.toolNames) {
				continue
			}
			ids = append(ids, entry.ID)
		}
	}
	return ids
}

func (s activationState) isToolVisible(toolName string) bool {
	if s.plugin == nil || toolName == s.plugin.ToolName() {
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
		if actTool, ok := t.(activateToolsTool); ok {
			actTool.state = s
			visible = append(visible, actTool)
			continue
		}
		if s.isToolVisible(t.Spec().Name) {
			visible = append(visible, t)
		}
	}
	return visible
}

func (s activationState) toolAnchors(visibleTools []tools.Tool) model.ToolAnchors {
	if s.plugin == nil || len(s.order) == 0 || len(visibleTools) == 0 {
		return model.ToolAnchors{}
	}
	visibleSet := make(map[string]struct{}, len(visibleTools))
	for _, t := range visibleTools {
		if t != nil {
			visibleSet[t.Spec().Name] = struct{}{}
		}
	}

	// Group entries activated by the same activate_tools call ID into one ToolAnchor.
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

func (s activationState) wrapResolver(inner tools.Resolver) tools.Resolver {
	if s.plugin == nil {
		return inner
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
	if r.inner == nil {
		return nil, nil
	}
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
	if r.state.plugin != nil {
		if owner, gated := r.state.plugin.gatedToolOwner[name]; gated {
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
	}
	if r.inner == nil {
		return nil, nil
	}
	return r.inner.Resolve(ctx, name)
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

		if t.state.activated != nil {
			if _, active := t.state.activated[resolvedID]; active {
				out.AlreadyActive = append(out.AlreadyActive, resolvedID)
				continue
			}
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
