package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/tools"
)

type activationAnchor struct {
	pluginID   string
	toolCallID string
}

// State is a read-only snapshot of the plugins active for one model turn.
type State struct {
	engine    *Engine
	activated map[string]struct{}
	order     []activationAnchor
}

// Result is the replayable JSON payload returned by the activation tool.
type Result struct {
	Activated     []ActivatedPlugin `json:"activated"`
	AlreadyActive []string          `json:"already_active,omitempty"`
	NotFound      []string          `json:"not_found,omitempty"`
}

// ActivatedPlugin describes the instructions and tools disclosed by activation.
type ActivatedPlugin struct {
	ID           string   `json:"id"`
	Name         string   `json:"name,omitempty"`
	Tools        []string `json:"tools"`
	Instructions string   `json:"instructions,omitempty"`
}

// Restore rebuilds activation state from successful activation tool results.
// Removed targets, unrelated tools and discarded history cannot restore access.
func (p *Engine) Restore(messages []*model.Message) State {
	st := State{
		engine:    p,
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

func (p *Engine) matchesActivateToolName(callName string) bool {
	if !p.cfg.namespaceTools {
		return callName == p.ToolName()
	}
	return plugin.MatchesToolCallNameWithMaxLen(callName, p.cfg.name, p.ToolName(), p.cfg.toolNameMaxLen)
}

func (p *Engine) restorablePlugins(parts []content.Part) []string {
	var ids []string
	for _, part := range parts {
		txt, ok := part.(content.Text)
		if !ok {
			continue
		}
		var out Result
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

func (s State) isToolVisible(toolName string) bool {
	if toolName == s.engine.WireToolName() {
		return true
	}
	owner, gated := s.engine.gatedToolOwner[toolName]
	if !gated {
		return true
	}
	_, active := s.activated[owner]
	return active
}

func (s State) filterTools(allTools []tools.Tool) []tools.Tool {
	visible := make([]tools.Tool, 0, len(allTools))
	for _, t := range allTools {
		if t == nil {
			continue
		}
		if act, ok := plugin.UnwrapTool(t).(activatePluginsTool); ok && act.state.engine == s.engine {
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

func (s State) collectActivatedResolverTools(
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
		target, ok := s.engine.targetByID[act.pluginID]
		if !ok || target.resolver == nil {
			continue
		}
		resolved, names, err := s.engine.resolveTargetTools(ctx, target)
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

func (s State) toolAnchors(visibleTools []tools.Tool, dynamicNames map[string][]string) model.ToolAnchors {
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
		target, ok := s.engine.targetByID[act.pluginID]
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
		if s.engine.cfg.anchorInstructions && target.instructions != "" {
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

func (s State) wrapResolver(inner tools.Resolver) tools.Resolver {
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

func (s State) collectActiveTargetResolvers() []tools.Resolver {
	if len(s.order) == 0 {
		return nil
	}
	var activePlugins []plugin.Plugin
	for _, act := range s.order {
		target, ok := s.engine.targetByID[act.pluginID]
		if !ok || target.resolver == nil {
			continue
		}
		src := target.source
		if s.engine.cfg.namespaceTools {
			compiled, err := plugin.CompileWithContext(s.engine.compileContext(), []plugin.Plugin{src})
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
	state State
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

func (s State) lookupInactiveOwners(name string) []string {
	if owner, gated := s.engine.gatedToolOwner[name]; gated {
		if _, active := s.activated[owner]; !active {
			return []string{owner}
		}
		return nil
	}
	if !s.engine.cfg.namespaceTools || strings.Contains(name, plugin.ToolNameSeparator) {
		return nil
	}
	owners := s.engine.targetsByTool[name]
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

func (s State) inactiveFeedbackError(name string, owners []string) error {
	wireTool := s.engine.WireToolName()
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

// ActiveIDs returns canonical plugin IDs in first-activation order.
func (s State) ActiveIDs() []string {
	ids := make([]string, len(s.order))
	for i, act := range s.order {
		ids[i] = act.pluginID
	}
	return ids
}

// Activate resolves a request against this turn's snapshot. It never mutates
// the current turn. Return the JSON-encoded Result as a successful activation
// tool result to make its targets available on the next turn.
func (s State) Activate(ctx context.Context, identifiers []string) (Result, error) {
	if s.engine == nil {
		return Result{}, errors.New("activator: missing engine")
	}
	if s.engine.err != nil {
		return Result{}, s.engine.err
	}
	if len(identifiers) == 0 {
		return Result{}, errors.New("identifiers must contain at least one plugin identifier")
	}
	out := Result{
		Activated: make([]ActivatedPlugin, 0, len(identifiers)),
	}
	seenResolved := make(map[string]struct{}, len(identifiers))
	for _, rawID := range identifiers {
		resolvedID, ok := s.engine.resolveIdentifier(rawID)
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

		if _, active := s.activated[resolvedID]; active {
			out.AlreadyActive = append(out.AlreadyActive, resolvedID)
			continue
		}
		target := s.engine.targetByID[resolvedID]
		_, discoveredNames, err := s.engine.resolveTargetTools(ctx, target)
		if err != nil {
			return Result{}, fmt.Errorf("activate plugin %q: %w", target.id, err)
		}
		if len(discoveredNames) == 0 {
			discoveredNames = []string{}
		}
		instructions := target.instructions
		if len(discoveredNames) > 0 && s.engine.cfg.anchorInstructions && s.engine.cfg.inlineTools {
			instructions = ""
		}
		out.Activated = append(out.Activated, ActivatedPlugin{
			ID:           target.id,
			Name:         target.displayName,
			Tools:        discoveredNames,
			Instructions: instructions,
		})
	}

	return out, nil
}
