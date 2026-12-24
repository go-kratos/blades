package plugin

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
	"github.com/go-kratos/feature"
)

const (
	FeatureToolNamespace = "ToolNamespace"

	ToolNameSeparator        = "____"
	ToolNameHashPrefix       = "MD5HASH_"
	DefaultToolNameMaxLength = 64
)

var ToolNamespaceFeatureSpec = model.FeatureSpec{
	Name:        FeatureToolNamespace,
	Default:     false,
	Stage:       feature.StageAlpha,
	Description: "Namespace plugin tool names with <plugin>____<tool> and enable reverse resolution",
}

type ToolName struct {
	Plugin string
	Tool   string
}

type ToolNameMaxLengthProvider interface {
	ToolNameMaxLength() int
}

type NamespacedTool interface {
	tools.Tool
	PluginName() string
	OriginalName() string
	MaxNameLength() int
	Unwrap() tools.Tool
}

type namespacedTool struct {
	inner      tools.Tool
	pluginName string
	origName   string
	wireName   string
	maxLen     int
	mangled    bool
}

type scheduledNamespacedTool struct {
	namespacedTool
	scheduled tools.ScheduledTool
}

func (t namespacedTool) Spec() tools.ToolSpec {
	spec := t.inner.Spec()
	spec.Name = t.wireName
	return spec
}

func (t namespacedTool) Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	return t.inner.Handle(ctx, input)
}

func (t namespacedTool) PluginName() string   { return t.pluginName }
func (t namespacedTool) OriginalName() string { return t.origName }
func (t namespacedTool) MaxNameLength() int   { return t.maxLen }
func (t namespacedTool) Unwrap() tools.Tool   { return t.inner }

func (t scheduledNamespacedTool) Schedule() tools.Schedule {
	return t.scheduled.Schedule()
}

func MangleToolName(pluginName, toolName string) string {
	return MangleToolNameWithMaxLen(pluginName, toolName, DefaultToolNameMaxLength)
}

func MangleToolNameWithMaxLen(pluginName, toolName string, maxLen int) string {
	if pluginName == "" {
		apiPart := NormalizeToolNameComponent(toolName)
		if maxLen > 0 && len(apiPart) >= maxLen {
			return HashToolNameComponent(toolName)
		}
		return apiPart
	}

	idPart := NormalizeToolNameComponent(pluginName)
	apiPart := NormalizeToolNameComponent(toolName)
	wire := idPart + ToolNameSeparator + apiPart
	if maxLen <= 0 || len(wire) < maxLen {
		return wire
	}

	apiPart = HashToolNameComponent(toolName)
	wire = idPart + ToolNameSeparator + apiPart
	if len(wire) < maxLen {
		return wire
	}

	idPart = HashToolNameComponent(pluginName)
	return idPart + ToolNameSeparator + apiPart
}

func SplitToolName(wireName string) (pluginPart, toolPart string, ok bool) {
	pluginPart, toolPart, ok = strings.Cut(wireName, ToolNameSeparator)
	if !ok || pluginPart == "" || toolPart == "" {
		return "", "", false
	}
	return pluginPart, toolPart, true
}

func UnmangleToolName(callName string, candidates []ToolName) (ToolName, bool) {
	return UnmangleToolNameWithMaxLen(callName, candidates, DefaultToolNameMaxLength)
}

func UnmangleToolNameWithMaxLen(callName string, candidates []ToolName, maxLen int) (ToolName, bool) {
	if callName == "" || len(candidates) == 0 {
		return ToolName{}, false
	}
	if matched, decided := matchUniqueCandidate(candidates, func(c ToolName) bool {
		return MangleToolNameWithMaxLen(c.Plugin, c.Tool, maxLen) == callName
	}); decided {
		return matched, matched != (ToolName{})
	}
	if !strings.Contains(callName, ToolNameSeparator) {
		if matched, decided := matchUniqueCandidate(candidates, func(c ToolName) bool {
			return c.Tool == callName
		}); decided {
			return matched, matched != (ToolName{})
		}
	}
	squashed := SquashToolName(callName)
	if squashed == "" {
		return ToolName{}, false
	}
	matched, decided := matchUniqueCandidate(candidates, func(c ToolName) bool {
		return SquashToolName(MangleToolNameWithMaxLen(c.Plugin, c.Tool, maxLen)) == squashed
	})
	return matched, decided && matched != (ToolName{})
}

func matchUniqueCandidate(candidates []ToolName, pred func(ToolName) bool) (ToolName, bool) {
	var (
		found   ToolName
		hasOne  bool
		seenRef = make(map[ToolName]struct{})
	)
	for _, c := range candidates {
		if !pred(c) {
			continue
		}
		if _, dup := seenRef[c]; dup {
			continue
		}
		seenRef[c] = struct{}{}
		if hasOne {
			return ToolName{}, true
		}
		found = c
		hasOne = true
	}
	return found, hasOne
}

func extractInternalNamespacedTool(t tools.Tool) (namespacedTool, bool) {
	switch v := t.(type) {
	case namespacedTool:
		return v, true
	case scheduledNamespacedTool:
		return v.namespacedTool, true
	default:
		return namespacedTool{}, false
	}
}

func TagTool(t tools.Tool, pluginName string) tools.Tool {
	if t == nil || pluginName == "" {
		return t
	}
	if _, ok := t.(NamespacedTool); ok {
		return t
	}
	scoped := tools.DefaultScheduleScope(t, pluginName)
	origName := scoped.Spec().Name
	return wrapNamespacedTool(scoped, pluginName, origName, origName, 0, false)
}

func MangleTool(t tools.Tool, pluginName string) tools.Tool {
	return MangleToolWithMaxLen(t, pluginName, DefaultToolNameMaxLength)
}

func MangleToolWithMaxLen(t tools.Tool, pluginName string, maxLen int) tools.Tool {
	if t == nil || pluginName == "" {
		return t
	}
	if nt, ok := extractInternalNamespacedTool(t); ok {
		if nt.mangled {
			return t
		}
		owner := nt.pluginName
		if owner == "" {
			owner = pluginName
		}
		wireName := MangleToolNameWithMaxLen(owner, nt.origName, maxLen)
		return wrapNamespacedTool(nt.inner, owner, nt.origName, wireName, maxLen, true)
	}
	if _, ok := t.(NamespacedTool); ok {
		return t
	}
	scoped := tools.DefaultScheduleScope(t, pluginName)
	origName := scoped.Spec().Name
	wireName := MangleToolNameWithMaxLen(pluginName, origName, maxLen)
	return wrapNamespacedTool(scoped, pluginName, origName, wireName, maxLen, true)
}

func wrapNamespacedTool(inner tools.Tool, pluginName, origName, wireName string, maxLen int, mangled bool) tools.Tool {
	base := namespacedTool{
		inner:      inner,
		pluginName: pluginName,
		origName:   origName,
		wireName:   wireName,
		maxLen:     maxLen,
		mangled:    mangled,
	}
	if st, ok := inner.(tools.ScheduledTool); ok {
		return scheduledNamespacedTool{namespacedTool: base, scheduled: st}
	}
	return base
}

func OriginalToolName(t tools.Tool) string {
	if nt, ok := t.(NamespacedTool); ok {
		return nt.OriginalName()
	}
	if t == nil {
		return ""
	}
	return t.Spec().Name
}

func ToolPluginName(t tools.Tool) string {
	if nt, ok := t.(NamespacedTool); ok {
		return nt.PluginName()
	}
	return ""
}

func UnwrapTool(t tools.Tool) tools.Tool {
	if nt, ok := t.(NamespacedTool); ok {
		return nt.Unwrap()
	}
	return t
}

func RewriteInnerTool(t tools.Tool, fn func(tools.Tool) tools.Tool) tools.Tool {
	if raw, ok := extractInternalNamespacedTool(t); ok {
		updated := fn(raw.inner)
		return wrapNamespacedTool(updated, raw.pluginName, raw.origName, raw.wireName, raw.maxLen, raw.mangled)
	}
	nt, ok := t.(NamespacedTool)
	if !ok {
		return fn(t)
	}
	updated := fn(nt.Unwrap())
	return wrapNamespacedTool(updated, nt.PluginName(), nt.OriginalName(), nt.Spec().Name, nt.MaxNameLength(), nt.Spec().Name != nt.OriginalName())
}

func rewrapModifiedTool(originalWrapper, replacement tools.Tool) tools.Tool {
	nt, ok := originalWrapper.(NamespacedTool)
	if !ok {
		return replacement
	}
	mangled := isMangledTool(originalWrapper)
	scoped := tools.DefaultScheduleScope(replacement, nt.PluginName())
	return wrapNamespacedTool(scoped, nt.PluginName(), nt.OriginalName(), originalWrapper.Spec().Name, nt.MaxNameLength(), mangled)
}

func isMangledTool(t tools.Tool) bool {
	if raw, ok := extractInternalNamespacedTool(t); ok {
		return raw.mangled
	}
	nt, ok := t.(NamespacedTool)
	return ok && t.Spec().Name != nt.OriginalName()
}

func MatchesToolCallName(callName, pluginName, toolName string) bool {
	return MatchesToolCallNameWithMaxLen(callName, pluginName, toolName, DefaultToolNameMaxLength)
}

func MatchesToolCallNameWithMaxLen(callName, pluginName, toolName string, maxLen int) bool {
	if callName == "" {
		return false
	}
	if callName == toolName {
		return true
	}
	wireName := MangleToolNameWithMaxLen(pluginName, toolName, maxLen)
	if callName == wireName {
		return true
	}
	squashedWire := SquashToolName(wireName)
	return squashedWire != "" && SquashToolName(callName) == squashedWire
}

func NormalizeToolNameComponent(name string) string {
	if name == "" || IsValidToolNameComponent(name) {
		return name
	}
	return HashToolNameComponent(name)
}

func IsValidToolNameComponent(name string) bool {
	if name == "" || strings.Contains(name, ToolNameSeparator) || strings.HasPrefix(name, ToolNameHashPrefix) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		valid := ('a' <= c && c <= 'z') ||
			('A' <= c && c <= 'Z') ||
			('0' <= c && c <= '9') ||
			c == '_' ||
			c == '-'
		if !valid {
			return false
		}
	}
	return true
}

func HashToolNameComponent(name string) string {
	sum := md5.Sum([]byte(name))
	return ToolNameHashPrefix + hex.EncodeToString(sum[:])[:12]
}

func SquashToolName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') {
			b.WriteByte(c)
			continue
		}
		if 'A' <= c && c <= 'Z' {
			b.WriteByte(c + ('a' - 'A'))
		}
	}
	return b.String()
}

func ResolveToolCall(callName string, offered []tools.Tool) (tools.Tool, error) {
	if callName == "" || len(offered) == 0 {
		return nil, nil
	}
	for _, t := range offered {
		if t != nil && t.Spec().Name == callName {
			return t, nil
		}
	}
	if !strings.Contains(callName, ToolNameSeparator) {
		if t, err := matchUniqueBareOfferedTool(callName, offered); t != nil || err != nil {
			return t, err
		}
	}
	return matchUniqueSquashedOfferedTool(callName, offered), nil
}

func WrapRepairResolver(inner tools.Resolver, offered []tools.Tool) tools.Resolver {
	if inner == nil {
		inner = noopToolResolver{}
	}
	base := offeredRepairResolver{inner: inner, offered: offered}
	if dyn, ok := inner.(tools.DynamicResolver); ok {
		return dynamicOfferedRepairResolver{offeredRepairResolver: base, dynamic: dyn}
	}
	return base
}

func UnwrapPlugin(p Plugin) Plugin {
	if np, ok := p.(namespacedPlugin); ok {
		return np.inner
	}
	return p
}

type namespacedPlugin struct {
	inner  Plugin
	maxLen int
}

func wrapNamespacedPlugin(p Plugin) Plugin {
	if p == nil {
		return nil
	}
	if np, ok := p.(namespacedPlugin); ok {
		return np
	}
	return namespacedPlugin{
		inner:  p,
		maxLen: pluginToolNameMaxLength(p),
	}
}

func (p namespacedPlugin) Name() string { return p.inner.Name() }

func (p namespacedPlugin) DisplayName() string { return DisplayName(p.inner) }

func (p namespacedPlugin) ToolNameMaxLength() int { return p.maxLen }

func (p namespacedPlugin) NewRun(ctx context.Context) (Plugin, error) {
	r, ok := p.inner.(Runner)
	if !ok {
		return p, nil
	}
	runInner, err := r.NewRun(ctx)
	if err != nil {
		return nil, err
	}
	return namespacedPlugin{inner: runInner, maxLen: p.maxLen}, nil
}

func (p namespacedPlugin) Description() string {
	d, ok := p.inner.(Describer)
	if !ok {
		return ""
	}
	return d.Description()
}

func (p namespacedPlugin) Prompt() prompt.Builder {
	pp, ok := p.inner.(PromptProvider)
	if !ok {
		return nil
	}
	return pp.Prompt()
}

func (p namespacedPlugin) ContextInjector() ContextInjector {
	cp, ok := p.inner.(ContextProvider)
	if !ok {
		return passthroughContextInjector{}
	}
	return cp.ContextInjector()
}

func (p namespacedPlugin) Tools() []tools.Tool {
	tp, ok := p.inner.(ToolProvider)
	if !ok {
		return nil
	}
	rawTools := tp.Tools()
	if len(rawTools) == 0 {
		return nil
	}
	scope := p.Name()
	out := make([]tools.Tool, 0, len(rawTools))
	for _, t := range rawTools {
		if t != nil {
			out = append(out, MangleToolWithMaxLen(t, scope, p.maxLen))
		}
	}
	return out
}

func (p namespacedPlugin) Resolver() tools.Resolver {
	rp, ok := p.inner.(ResolverProvider)
	if !ok {
		return nil
	}
	return scopeResolver(rp.Resolver(), p.Name(), true, p.maxLen)
}

func (p namespacedPlugin) Policy() policy.Policy {
	pp, ok := p.inner.(PolicyProvider)
	if !ok {
		return nil
	}
	return pp.Policy()
}

func (p namespacedPlugin) Hook() hook.Hook {
	hp, ok := p.inner.(HookProvider)
	if !ok {
		return nil
	}
	return hp.Hook()
}

func (p namespacedPlugin) TransformRequest(ctx context.Context, req *model.Request) (*model.Request, error) {
	t, ok := p.inner.(ModelRequestTransformer)
	if !ok {
		return req, nil
	}
	return t.TransformRequest(ctx, req)
}

func (p namespacedPlugin) PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error) {
	tp, ok := p.inner.(TurnPlanner)
	if !ok {
		return TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	return tp.PlanTurn(ctx, turn)
}

func hasNamespacedTools(plugins []Plugin, allTools []tools.Tool) bool {
	for _, p := range plugins {
		if _, ok := p.(namespacedPlugin); ok {
			return true
		}
	}
	for _, t := range allTools {
		if isMangledTool(t) {
			return true
		}
	}
	return false
}

func pluginToolNameMaxLength(p Plugin) int {
	if mp, ok := p.(ToolNameMaxLengthProvider); ok {
		return mp.ToolNameMaxLength()
	}
	return DefaultToolNameMaxLength
}

func matchesPluginIdentifier(segment, pluginName string) bool {
	return segment == NormalizeToolNameComponent(pluginName) || segment == HashToolNameComponent(pluginName)
}

type noopToolResolver struct{}

func (noopToolResolver) List(context.Context) ([]tools.Tool, error)          { return nil, nil }
func (noopToolResolver) Resolve(context.Context, string) (tools.Tool, error) { return nil, nil }

type offeredRepairResolver struct {
	inner   tools.Resolver
	offered []tools.Tool
}

type dynamicOfferedRepairResolver struct {
	offeredRepairResolver
	dynamic tools.DynamicResolver
}

func (r offeredRepairResolver) List(ctx context.Context) ([]tools.Tool, error) {
	return r.inner.List(ctx)
}

func (r dynamicOfferedRepairResolver) ListTurn(ctx context.Context) ([]tools.Tool, error) {
	return r.dynamic.ListTurn(ctx)
}

func (r offeredRepairResolver) Resolve(ctx context.Context, name string) (tools.Tool, error) {
	if t, err := ResolveToolCall(name, r.offered); t != nil || err != nil {
		return t, err
	}
	return r.inner.Resolve(ctx, name)
}

func matchUniqueBareOfferedTool(bareName string, offered []tools.Tool) (tools.Tool, error) {
	var (
		matches   []tools.Tool
		wireNames []string
		seenWire  = make(map[string]struct{})
	)
	for _, t := range offered {
		if t == nil || OriginalToolName(t) != bareName {
			continue
		}
		wire := t.Spec().Name
		if _, dup := seenWire[wire]; dup {
			continue
		}
		seenWire[wire] = struct{}{}
		matches = append(matches, t)
		wireNames = append(wireNames, wire)
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return matches[0], nil
	default:
		return nil, &tools.ErrResolveFeedback{
			Message: fmt.Sprintf(
				"ambiguous tool name %q matches multiple active tools (%s); call using the full tool name",
				bareName,
				strings.Join(wireNames, ", "),
			),
		}
	}
}

func matchUniqueSquashedOfferedTool(rawName string, offered []tools.Tool) tools.Tool {
	squashed := SquashToolName(rawName)
	if squashed == "" {
		return nil
	}
	var (
		matched  tools.Tool
		seenWire = make(map[string]struct{})
	)
	for _, t := range offered {
		if t == nil {
			continue
		}
		wire := t.Spec().Name
		if _, dup := seenWire[wire]; dup {
			continue
		}
		if SquashToolName(wire) != squashed {
			continue
		}
		seenWire[wire] = struct{}{}
		if matched != nil {
			return nil
		}
		matched = t
	}
	return matched
}
