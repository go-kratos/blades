package plugin

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/go-kratos/blades/model"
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

type FeatureConfigurer interface {
	ConfigureFeatures(features model.Features) Plugin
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

func FormatToolName(pluginName, toolName string) string {
	return FormatToolNameWithMaxLen(pluginName, toolName, DefaultToolNameMaxLength)
}

func FormatToolNameWithMaxLen(pluginName, toolName string, maxLen int) string {
	if pluginName == "" {
		apiPart := normalizeToolNameComponent(toolName)
		if maxLen > 0 && len(apiPart) >= maxLen {
			return hashToolNameComponent(toolName)
		}
		return apiPart
	}

	idPart := normalizeToolNameComponent(pluginName)
	apiPart := normalizeToolNameComponent(toolName)
	wire := idPart + ToolNameSeparator + apiPart
	if maxLen <= 0 || len(wire) < maxLen {
		return wire
	}

	apiPart = hashToolNameComponent(toolName)
	wire = idPart + ToolNameSeparator + apiPart
	if len(wire) < maxLen {
		return wire
	}

	idPart = hashToolNameComponent(pluginName)
	return idPart + ToolNameSeparator + apiPart
}

func NamespaceTool(t tools.Tool, pluginName string) tools.Tool {
	return NamespaceToolWithMaxLen(t, pluginName, DefaultToolNameMaxLength)
}

func NamespaceToolWithMaxLen(t tools.Tool, pluginName string, maxLen int) tools.Tool {
	if t == nil || pluginName == "" {
		return t
	}
	if _, ok := t.(NamespacedTool); ok {
		return t
	}
	scoped := tools.DefaultScheduleScope(t, pluginName)
	origName := scoped.Spec().Name
	wireName := FormatToolNameWithMaxLen(pluginName, origName, maxLen)
	return wrapNamespacedTool(scoped, pluginName, origName, wireName, maxLen)
}

func wrapNamespacedTool(inner tools.Tool, pluginName, origName, wireName string, maxLen int) tools.Tool {
	base := namespacedTool{
		inner:      inner,
		pluginName: pluginName,
		origName:   origName,
		wireName:   wireName,
		maxLen:     maxLen,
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
	nt, ok := t.(NamespacedTool)
	if !ok {
		return fn(t)
	}
	updated := fn(nt.Unwrap())
	return wrapNamespacedTool(updated, nt.PluginName(), nt.OriginalName(), nt.Spec().Name, nt.MaxNameLength())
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
	wireName := FormatToolNameWithMaxLen(pluginName, toolName, maxLen)
	if callName == wireName {
		return true
	}
	squashedWire := squashToolName(wireName)
	return squashedWire != "" && squashToolName(callName) == squashedWire
}

func pluginToolNameMaxLength(p Plugin) int {
	if mp, ok := p.(ToolNameMaxLengthProvider); ok {
		return mp.ToolNameMaxLength()
	}
	return DefaultToolNameMaxLength
}

func normalizeToolNameComponent(name string) string {
	if name == "" || isValidToolNameComponent(name) {
		return name
	}
	return hashToolNameComponent(name)
}

func isValidToolNameComponent(name string) bool {
	if name == "" {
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

func hashToolNameComponent(name string) string {
	sum := md5.Sum([]byte(name))
	return ToolNameHashPrefix + hex.EncodeToString(sum[:])[:12]
}

func matchesPluginIdentifier(segment, pluginName string) bool {
	return segment == normalizeToolNameComponent(pluginName) || segment == hashToolNameComponent(pluginName)
}

func squashToolName(name string) string {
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

type noopToolResolver struct{}

func (noopToolResolver) List(context.Context) ([]tools.Tool, error)          { return nil, nil }
func (noopToolResolver) Resolve(context.Context, string) (tools.Tool, error) { return nil, nil }

func wrapOfferedRepairResolver(inner tools.Resolver, offered []tools.Tool) tools.Resolver {
	if inner == nil {
		inner = noopToolResolver{}
	}
	base := offeredRepairResolver{inner: inner, offered: offered}
	if dyn, ok := inner.(tools.DynamicResolver); ok {
		return dynamicOfferedRepairResolver{offeredRepairResolver: base, dynamic: dyn}
	}
	return base
}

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
	if t, err := resolveFromOfferedTools(name, r.offered); t != nil || err != nil {
		return t, err
	}
	return r.inner.Resolve(ctx, name)
}

func resolveFromOfferedTools(name string, offered []tools.Tool) (tools.Tool, error) {
	if name == "" || len(offered) == 0 {
		return nil, nil
	}
	for _, t := range offered {
		if t != nil && t.Spec().Name == name {
			return t, nil
		}
	}
	if !strings.Contains(name, ToolNameSeparator) {
		if t, err := matchUniqueBareOfferedTool(name, offered); t != nil || err != nil {
			return t, err
		}
	}
	return matchUniqueSquashedOfferedTool(name, offered), nil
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
	squashed := squashToolName(rawName)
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
		if squashToolName(wire) != squashed {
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
