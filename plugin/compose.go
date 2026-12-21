package plugin

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

var ErrEmptyPluginName = errors.New("plugin: name must not be empty")

func Compile(plugins []Plugin) ([]Plugin, error) {
	return CompileWithFeatures(plugins, model.DisabledFeatures())
}

func CompileWithFeatures(plugins []Plugin, features model.Features) ([]Plugin, error) {
	if len(plugins) == 0 {
		return nil, nil
	}
	if features == nil {
		features = model.DisabledFeatures()
	}
	compiled := make([]Plugin, 0, len(plugins))
	indexByName := make(map[string]int, len(plugins))

	for _, p := range plugins {
		if p == nil {
			continue
		}
		if fc, ok := p.(FeatureConfigurer); ok {
			p = fc.ConfigureFeatures(features)
		}
		name := strings.TrimSpace(p.Name())
		if name == "" {
			return nil, ErrEmptyPluginName
		}
		if idx, exists := indexByName[name]; exists {
			merger, ok := compiled[idx].(Merger)
			if !ok {
				return nil, fmt.Errorf("plugin: duplicate plugin %q", name)
			}
			merged, err := merger.Merge(p)
			if err != nil {
				return nil, err
			}
			compiled[idx] = merged
			continue
		}
		indexByName[name] = len(compiled)
		compiled = append(compiled, p)
	}

	for _, p := range compiled {
		if v, ok := p.(Validator); ok {
			if err := v.Validate(); err != nil {
				return nil, err
			}
		}
	}
	return compiled, nil
}

func StartRun(ctx context.Context, plugins []Plugin) ([]Plugin, error) {
	if len(plugins) == 0 {
		return nil, nil
	}
	active := make([]Plugin, len(plugins))
	for i, p := range plugins {
		instance, err := startSingleRun(ctx, p)
		if err != nil {
			return nil, err
		}
		active[i] = instance
	}
	return active, nil
}

func startSingleRun(ctx context.Context, p Plugin) (Plugin, error) {
	r, ok := p.(Runner)
	if !ok {
		return p, nil
	}
	return r.NewRun(ctx)
}

const toolsBlockDescription = "The tools you can use below"

var xmlTextDelimiterReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
)

type toolsBlockXML struct {
	XMLName     xml.Name `xml:"tools"`
	Description string   `xml:"description,attr"`
	Body        string   `xml:",innerxml"`
}

type toolItemXML struct {
	XMLName xml.Name `xml:"tool"`
	Name    string   `xml:"name,attr"`
	Body    string   `xml:",innerxml"`
}

type toolInstructionsXML struct {
	XMLName xml.Name `xml:"tool.instructions"`
	Body    string   `xml:",innerxml"`
}

func CollectPrompts(plugins []Plugin) []prompt.Builder {
	var builders []prompt.Builder
	for _, p := range plugins {
		if pp, ok := p.(PromptProvider); ok {
			if b := pp.Prompt(); b != nil {
				builders = append(builders, b)
			}
		}
	}
	return builders
}

func SystemPromptSection(plugins []Plugin) prompt.Section {
	return func(ctx context.Context) ([]content.Part, error) {
		rendered, err := FormatSystemPromptXML(ctx, plugins)
		if err != nil || rendered == "" {
			return nil, err
		}
		return []content.Part{content.Text{Text: rendered}}, nil
	}
}

func FormatSystemPromptXML(ctx context.Context, plugins []Plugin) (string, error) {
	var items []string
	for _, p := range plugins {
		item, err := formatPluginToolXML(ctx, p)
		if err != nil {
			return "", err
		}
		if item != "" {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return "", nil
	}
	encoded, err := xml.Marshal(toolsBlockXML{
		Description: toolsBlockDescription,
		Body:        "\n" + strings.Join(items, "\n") + "\n",
	})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func formatPluginToolXML(ctx context.Context, p Plugin) (string, error) {
	instructions, err := buildPluginInstructions(ctx, p)
	if err != nil {
		return "", err
	}
	if instructions != "" {
		instXML, err := xml.Marshal(toolInstructionsXML{Body: instructions})
		if err != nil {
			return "", err
		}
		itemXML, err := xml.Marshal(toolItemXML{
			Name: p.Name(),
			Body: "\n" + string(instXML) + "\n",
		})
		return string(itemXML), err
	}
	desc, ok := p.(Describer)
	if !ok {
		return "", nil
	}
	summary := strings.TrimSpace(desc.Description())
	if summary == "" {
		return "", nil
	}
	itemXML, err := xml.Marshal(toolItemXML{
		Name: p.Name(),
		Body: xmlTextDelimiterReplacer.Replace(summary),
	})
	return string(itemXML), err
}

func buildPluginInstructions(ctx context.Context, p Plugin) (string, error) {
	pp, ok := p.(PromptProvider)
	if !ok || pp.Prompt() == nil {
		return "", nil
	}
	parts, err := pp.Prompt().Build(ctx)
	if err != nil {
		return "", err
	}
	text, err := prompt.JoinText(parts)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(text), nil
}

func CollectTools(plugins []Plugin) []tools.Tool {
	return CollectToolsWithFeatures(plugins, model.DisabledFeatures())
}

func CollectToolsWithFeatures(plugins []Plugin, features model.Features) []tools.Tool {
	if features == nil {
		features = model.DisabledFeatures()
	}
	namespace := features.Enabled(FeatureToolNamespace)
	var out []tools.Tool
	for _, p := range plugins {
		tp, ok := p.(ToolProvider)
		if !ok {
			continue
		}
		scope := p.Name()
		maxLen := pluginToolNameMaxLength(p)
		for _, t := range tp.Tools() {
			if t == nil {
				continue
			}
			if namespace {
				out = append(out, NamespaceToolWithMaxLen(t, scope, maxLen))
				continue
			}
			out = append(out, tools.DefaultScheduleScope(t, scope))
		}
	}
	return out
}

func CollectResolver(base tools.Resolver, plugins []Plugin) tools.Resolver {
	return CollectResolverWithFeatures(base, plugins, model.DisabledFeatures())
}

func CollectResolverWithFeatures(base tools.Resolver, plugins []Plugin, features model.Features) tools.Resolver {
	if features == nil {
		features = model.DisabledFeatures()
	}
	namespace := features.Enabled(FeatureToolNamespace)
	resolvers := make([]tools.Resolver, 0, 1+len(plugins))
	resolvers = append(resolvers, base)
	for _, p := range plugins {
		if rp, ok := p.(ResolverProvider); ok {
			resolvers = append(resolvers, scopeResolver(rp.Resolver(), p.Name(), namespace, pluginToolNameMaxLength(p)))
		}
	}
	return ChainResolvers(resolvers...)
}

func CollectPolicy(agentPolicy policy.Policy, plugins []Plugin) policy.Policy {
	policies := make([]policy.Policy, 0, len(plugins)+1)
	for _, p := range plugins {
		if pp, ok := p.(PolicyProvider); ok {
			policies = append(policies, scopePolicy(pp.Policy(), p.Name()))
		}
	}
	policies = append(policies, agentPolicy)
	return ChainPolicies(policies...)
}

func ChainPolicies(policies ...policy.Policy) policy.Policy {
	nonNil := make([]policy.Policy, 0, len(policies))
	for _, pol := range policies {
		if pol != nil {
			nonNil = append(nonNil, pol)
		}
	}
	switch len(nonNil) {
	case 0:
		return nil
	case 1:
		return nonNil[0]
	default:
		return policy.Chain(nonNil...)
	}
}

func CollectHooks(agentHooks []hook.Hook, plugins []Plugin) []hook.Hook {
	var hooks []hook.Hook
	for _, p := range plugins {
		if hp, ok := p.(HookProvider); ok {
			if h := hp.Hook(); h != nil {
				hooks = append(hooks, h)
			}
		}
	}
	for _, h := range agentHooks {
		if h != nil {
			hooks = append(hooks, h)
		}
	}
	return hooks
}

func PlanTurn(ctx context.Context, plugins []Plugin, initial TurnContext) (TurnPlan, error) {
	return PlanTurnWithFeatures(ctx, plugins, initial, model.DisabledFeatures())
}

func PlanTurnWithFeatures(
	ctx context.Context,
	plugins []Plugin,
	initial TurnContext,
	features model.Features,
) (TurnPlan, error) {
	if features == nil {
		features = model.DisabledFeatures()
	}
	cur := TurnContext{
		Messages: initial.Messages,
		Tools:    initial.Tools,
		Resolver: initial.Resolver,
	}
	var (
		anchors []model.ToolAnchor
		notice  string
	)
	for _, p := range plugins {
		tp, ok := p.(TurnPlanner)
		if !ok {
			continue
		}
		plan, err := tp.PlanTurn(ctx, cur)
		if err != nil {
			return TurnPlan{}, err
		}
		cur.Tools = plan.Tools
		cur.Resolver = plan.Resolver
		if len(plan.Anchors.Anchors) > 0 {
			anchors = append(anchors, plan.Anchors.Anchors...)
		}
		if notice == "" && plan.Anchors.Notice != "" {
			notice = plan.Anchors.Notice
		}
	}
	if features.Enabled(FeatureToolNamespace) {
		cur.Resolver = wrapOfferedRepairResolver(cur.Resolver, cur.Tools)
	}
	return TurnPlan{
		Tools:    cur.Tools,
		Resolver: cur.Resolver,
		Anchors: model.ToolAnchors{
			Anchors: anchors,
			Notice:  notice,
		},
	}, nil
}

func ChainResolvers(resolvers ...tools.Resolver) tools.Resolver {
	nonNil := make([]tools.Resolver, 0, len(resolvers))
	hasDynamic := false
	for _, r := range resolvers {
		if r == nil {
			continue
		}
		if _, ok := r.(tools.DynamicResolver); ok {
			hasDynamic = true
		}
		nonNil = append(nonNil, r)
	}
	switch len(nonNil) {
	case 0:
		return nil
	case 1:
		return nonNil[0]
	}
	base := chainedResolver{resolvers: nonNil}
	if hasDynamic {
		return dynamicChainedResolver{chainedResolver: base}
	}
	return base
}

type chainedResolver struct {
	resolvers []tools.Resolver
}

func (c chainedResolver) List(ctx context.Context) ([]tools.Tool, error) {
	var out []tools.Tool
	for _, r := range c.resolvers {
		ts, err := r.List(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, ts...)
	}
	return out, nil
}

func (c chainedResolver) Resolve(ctx context.Context, name string) (tools.Tool, error) {
	var firstFeedback error
	for _, r := range c.resolvers {
		t, err := r.Resolve(ctx, name)
		if err != nil {
			if _, ok := tools.IsResolveFeedback(err); ok {
				if firstFeedback == nil {
					firstFeedback = err
				}
				continue
			}
			return nil, err
		}
		if t != nil {
			return t, nil
		}
	}
	if firstFeedback != nil {
		return nil, firstFeedback
	}
	return nil, nil
}

type dynamicChainedResolver struct {
	chainedResolver
}

func (c dynamicChainedResolver) ListTurn(ctx context.Context) ([]tools.Tool, error) {
	var out []tools.Tool
	for _, r := range c.resolvers {
		ts, err := listResolverTurn(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, ts...)
	}
	return out, nil
}

func listResolverTurn(ctx context.Context, r tools.Resolver) ([]tools.Tool, error) {
	if dyn, ok := r.(tools.DynamicResolver); ok {
		return dyn.ListTurn(ctx)
	}
	return r.List(ctx)
}

func ChainHooks(hooks ...hook.Hook) hook.Hook {
	nonNil := make([]hook.Hook, 0, len(hooks))
	for _, h := range hooks {
		if h != nil {
			nonNil = append(nonNil, h)
		}
	}
	switch len(nonNil) {
	case 0:
		return nil
	case 1:
		return nonNil[0]
	default:
		return compositeHook{hooks: nonNil}
	}
}

type compositeHook struct {
	hooks []hook.Hook
}

func (c compositeHook) BeforeModel(ctx context.Context, req *model.Request) error {
	for _, h := range c.hooks {
		if err := h.BeforeModel(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) AfterModel(ctx context.Context, req *model.Request, resp *model.Response, callErr error) error {
	for _, h := range c.hooks {
		if err := h.AfterModel(ctx, req, resp, callErr); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) BeforeTool(ctx context.Context, call *hook.ToolCall) error {
	for _, h := range c.hooks {
		if err := h.BeforeTool(ctx, call); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) AfterTool(ctx context.Context, call *hook.ToolCall, res *tools.Result, callErr error) error {
	for _, h := range c.hooks {
		if err := h.AfterTool(ctx, call, res, callErr); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) BeforeTurn(ctx context.Context, t *hook.Turn) error {
	for _, h := range c.hooks {
		if err := h.BeforeTurn(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

func (c compositeHook) AfterTurn(ctx context.Context, t *hook.Turn, summary *hook.TurnSummary, turnErr error) error {
	for _, h := range c.hooks {
		if err := h.AfterTurn(ctx, t, summary, turnErr); err != nil {
			return err
		}
	}
	return nil
}

type scopedPolicy struct {
	inner policy.Policy
	scope string
}

func scopePolicy(pol policy.Policy, scope string) policy.Policy {
	if pol == nil || scope == "" {
		return pol
	}
	return scopedPolicy{inner: pol, scope: scope}
}

func (p scopedPolicy) Check(ctx context.Context, req policy.ToolRequest) (policy.Decision, error) {
	nt, ok := req.Tool.(NamespacedTool)
	if !ok || nt.PluginName() != p.scope {
		return p.inner.Check(ctx, req)
	}
	unwrapped := nt.Unwrap()
	dec, err := p.inner.Check(ctx, policy.ToolRequest{Tool: unwrapped, Input: req.Input})
	if err != nil {
		return dec, err
	}
	if dec.Action == policy.Modify && dec.Modified != nil && dec.Modified.Tool != nil && dec.Modified.Tool.Spec().Name == unwrapped.Spec().Name {
		modified := *dec.Modified
		modified.Tool = req.Tool
		dec.Modified = &modified
	}
	return dec, nil
}

type scopedResolver struct {
	inner     tools.Resolver
	scope     string
	namespace bool
	maxLen    int
}

type dynamicScopedResolver struct {
	scopedResolver
	dynamic tools.DynamicResolver
}

func scopeResolver(r tools.Resolver, scope string, namespace bool, maxLen int) tools.Resolver {
	if r == nil || scope == "" {
		return r
	}
	base := scopedResolver{inner: r, scope: scope, namespace: namespace, maxLen: maxLen}
	if dyn, ok := r.(tools.DynamicResolver); ok {
		return dynamicScopedResolver{scopedResolver: base, dynamic: dyn}
	}
	return base
}

func (r scopedResolver) List(ctx context.Context) ([]tools.Tool, error) {
	ts, err := r.inner.List(ctx)
	if err != nil {
		return nil, err
	}
	return r.wrapTools(ts), nil
}

func (r scopedResolver) Resolve(ctx context.Context, name string) (tools.Tool, error) {
	if !r.namespace {
		t, err := r.inner.Resolve(ctx, name)
		if err != nil || t == nil {
			return t, err
		}
		return tools.DefaultScheduleScope(t, r.scope), nil
	}
	return r.resolveNamespaced(ctx, name)
}

func (r scopedResolver) resolveNamespaced(ctx context.Context, name string) (tools.Tool, error) {
	idPart, apiPart, hasSep := strings.Cut(name, ToolNameSeparator)
	if !hasSep || !matchesPluginIdentifier(idPart, r.scope) {
		return nil, nil
	}
	if !strings.HasPrefix(apiPart, ToolNameHashPrefix) {
		t, err := r.inner.Resolve(ctx, apiPart)
		if err != nil || t == nil {
			return t, err
		}
		return NamespaceToolWithMaxLen(t, r.scope, r.maxLen), nil
	}
	ts, err := listResolverTurn(ctx, r.inner)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if t == nil {
			continue
		}
		wrapped := NamespaceToolWithMaxLen(t, r.scope, r.maxLen)
		if wrapped.Spec().Name == name {
			return wrapped, nil
		}
	}
	return nil, nil
}

func (r dynamicScopedResolver) ListTurn(ctx context.Context) ([]tools.Tool, error) {
	ts, err := r.dynamic.ListTurn(ctx)
	if err != nil {
		return nil, err
	}
	return r.wrapTools(ts), nil
}

func (r scopedResolver) wrapTools(ts []tools.Tool) []tools.Tool {
	if len(ts) == 0 {
		return ts
	}
	out := make([]tools.Tool, 0, len(ts))
	for _, t := range ts {
		if t == nil {
			continue
		}
		if r.namespace {
			out = append(out, NamespaceToolWithMaxLen(t, r.scope, r.maxLen))
			continue
		}
		out = append(out, tools.DefaultScheduleScope(t, r.scope))
	}
	return out
}
