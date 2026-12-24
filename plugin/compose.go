package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"text/template"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

var ErrEmptyPluginName = errors.New("plugin: name must not be empty")

func Compile(plugins []Plugin) ([]Plugin, error) {
	return CompileWithContext(CompileContext{}, plugins)
}

func CompileWithContext(ctx CompileContext, plugins []Plugin) ([]Plugin, error) {
	if len(plugins) == 0 {
		return nil, nil
	}
	compiled := make([]Plugin, 0, len(plugins))
	indexByName := make(map[string]int, len(plugins))

	for _, raw := range plugins {
		if raw == nil {
			continue
		}
		p := UnwrapPlugin(raw)
		origName := strings.TrimSpace(p.Name())
		if c, ok := p.(Compiler); ok {
			p = c.Compile(ctx)
			if p == nil {
				return nil, fmt.Errorf("plugin %q: Compile returned nil", origName)
			}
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

	namespace := ctx.Enabled(FeatureToolNamespace)
	for i, p := range compiled {
		if v, ok := p.(Validator); ok {
			if err := v.Validate(); err != nil {
				return nil, err
			}
		}
		if namespace {
			compiled[i] = wrapNamespacedPlugin(p)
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

var (
	xmlAttrReplacer = strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
	)
	xmlTextDelimiterReplacer = strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	)
	systemPluginsTmpl = template.Must(template.New("plugins").Funcs(template.FuncMap{
		"xmlAttr": xmlAttrReplacer.Replace,
		"xmlText": xmlTextDelimiterReplacer.Replace,
	}).Parse(`<plugins description="The plugins you can use below">
{{- range .}}
{{- if .Instructions}}
<plugin name="{{xmlAttr .Name}}">
<plugin.instructions>{{.Instructions}}</plugin.instructions>
</plugin>
{{- else}}
<plugin name="{{xmlAttr .Name}}">{{xmlText .Description}}</plugin>
{{- end}}
{{- end}}
</plugins>`))
)

type pluginPromptItem struct {
	Name         string
	Instructions string
	Description  string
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

// FormatSystemPromptXML escapes plugin names and descriptions. Instructions
// are trusted prompt fragments and may contain markup such as <available_skills>.
func FormatSystemPromptXML(ctx context.Context, plugins []Plugin) (string, error) {
	items := make([]pluginPromptItem, 0, len(plugins))
	for _, p := range plugins {
		item, ok, err := buildPluginPromptItem(ctx, p)
		if err != nil {
			return "", err
		}
		if ok {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return "", nil
	}
	var buf bytes.Buffer
	if err := systemPluginsTmpl.Execute(&buf, items); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func buildPluginPromptItem(ctx context.Context, p Plugin) (pluginPromptItem, bool, error) {
	instructions, err := buildPluginInstructions(ctx, p)
	if err != nil {
		return pluginPromptItem{}, false, err
	}
	if instructions != "" {
		return pluginPromptItem{
			Name:         p.Name(),
			Instructions: instructions,
		}, true, nil
	}
	desc, ok := p.(Describer)
	if !ok {
		return pluginPromptItem{}, false, nil
	}
	summary := strings.TrimSpace(desc.Description())
	if summary == "" {
		return pluginPromptItem{}, false, nil
	}
	return pluginPromptItem{
		Name:        p.Name(),
		Description: summary,
	}, true, nil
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
	var out []tools.Tool
	for _, p := range plugins {
		tp, ok := p.(ToolProvider)
		if !ok {
			continue
		}
		scope := p.Name()
		for _, t := range tp.Tools() {
			if t == nil {
				continue
			}
			out = append(out, TagTool(t, scope))
		}
	}
	return out
}

func CollectResolver(base tools.Resolver, plugins []Plugin) tools.Resolver {
	var resolvers []tools.Resolver
	resolvers = appendFlattenedResolvers(resolvers, base)
	for _, p := range plugins {
		if rp, ok := p.(ResolverProvider); ok {
			resolvers = appendFlattenedResolvers(resolvers, scopeResolver(rp.Resolver(), p.Name(), false, pluginToolNameMaxLength(p)))
		}
	}
	hasDynamic := false
	for _, r := range resolvers {
		if _, ok := r.(tools.DynamicResolver); ok {
			hasDynamic = true
			break
		}
	}
	if hasDynamic {
		for i, r := range resolvers {
			if _, ok := r.(tools.DynamicResolver); !ok {
				resolvers[i] = &cachedListResolver{inner: r}
			}
		}
	}
	return ChainResolvers(resolvers...)
}

func appendFlattenedResolvers(dst []tools.Resolver, r tools.Resolver) []tools.Resolver {
	if r == nil {
		return dst
	}
	switch v := r.(type) {
	case chainedResolver:
		for _, child := range v.resolvers {
			dst = appendFlattenedResolvers(dst, child)
		}
		return dst
	case dynamicChainedResolver:
		for _, child := range v.resolvers {
			dst = appendFlattenedResolvers(dst, child)
		}
		return dst
	default:
		return append(dst, r)
	}
}

type cachedListResolver struct {
	inner  tools.Resolver
	mu     sync.Mutex
	listed bool
	tools  []tools.Tool
}

func (r *cachedListResolver) List(ctx context.Context) ([]tools.Tool, error) {
	r.mu.Lock()
	if r.listed {
		out := slices.Clone(r.tools)
		r.mu.Unlock()
		return out, nil
	}
	r.mu.Unlock()

	ts, err := r.inner.List(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if !r.listed {
		r.tools = slices.Clone(ts)
		r.listed = true
	}
	out := slices.Clone(r.tools)
	r.mu.Unlock()
	return out, nil
}

func (r *cachedListResolver) Resolve(ctx context.Context, name string) (tools.Tool, error) {
	return r.inner.Resolve(ctx, name)
}

func CollectPolicy(agentPolicy policy.Policy, plugins []Plugin) policy.Policy {
	policies := make([]policy.Policy, 0, len(plugins)+1)
	allScoped := agentPolicy == nil
	for _, p := range plugins {
		pp, ok := p.(PolicyProvider)
		if !ok {
			continue
		}
		pol := pp.Policy()
		if pol == nil {
			continue
		}
		if isScopedPolicy(pol) {
			policies = append(policies, pol)
			continue
		}
		if pluginOwnsTools(p) {
			policies = append(policies, scopePolicy(pol, p.Name()))
			continue
		}
		allScoped = false
		policies = append(policies, pol)
	}
	policies = append(policies, agentPolicy)
	chained := ChainPolicies(policies...)
	if chained != nil && allScoped && !isScopedPolicy(chained) {
		return scopedPolicyGroup{Policy: chained}
	}
	return chained
}

func pluginOwnsTools(p Plugin) bool {
	if tp, ok := p.(ToolProvider); ok && len(tp.Tools()) > 0 {
		return true
	}
	rp, ok := p.(ResolverProvider)
	return ok && rp.Resolver() != nil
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
		return chainedPolicy{policies: nonNil}
	}
}

type chainedPolicy struct {
	policies []policy.Policy
}

func (c chainedPolicy) Check(ctx context.Context, req policy.ToolRequest) (policy.Decision, error) {
	cur := req
	modified := false
	for _, p := range c.policies {
		d, err := p.Check(ctx, cur)
		if err != nil {
			return policy.Decision{Action: policy.Deny, Reason: err.Error()}, err
		}
		switch d.Action {
		case policy.Allow:
			continue
		case policy.Deny, policy.Ask:
			return d, nil
		case policy.Modify:
			if d.Modified == nil {
				return policy.Decision{Action: policy.Deny, Reason: "policy modify missing request"}, nil
			}
			if d.Modified.Tool == nil || cur.Tool == nil || d.Modified.Tool.Spec().Name != cur.Tool.Spec().Name {
				return policy.Decision{Action: policy.Deny, Reason: "policy modify changed tool"}, nil
			}
			cur = *d.Modified
			modified = true
		default:
			return policy.Decision{Action: policy.Deny, Reason: "unknown policy action: " + string(d.Action)}, nil
		}
	}
	if modified {
		return policy.Decision{Action: policy.Modify, Modified: &cur}, nil
	}
	return policy.Decision{Action: policy.Allow}, nil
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
	if hasNamespacedTools(plugins, cur.Tools) {
		cur.Resolver = WrapRepairResolver(cur.Resolver, cur.Tools)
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
	var (
		firstFeedback error
		firstErr      error
	)
	for _, r := range c.resolvers {
		t, err := r.Resolve(ctx, name)
		if err != nil {
			if _, ok := tools.IsResolveFeedback(err); ok {
				if firstFeedback == nil {
					firstFeedback = err
				}
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if t != nil {
			return t, nil
		}
	}
	if firstFeedback != nil {
		return nil, firstFeedback
	}
	return nil, firstErr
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

type scopedPolicyGroup struct {
	policy.Policy
}

type scopedPolicy struct {
	inner policy.Policy
	scope string
}

func isScopedPolicy(pol policy.Policy) bool {
	switch pol.(type) {
	case scopedPolicy, scopedPolicyGroup:
		return true
	default:
		return false
	}
}

func scopePolicy(pol policy.Policy, scope string) policy.Policy {
	if pol == nil || scope == "" || isScopedPolicy(pol) {
		return pol
	}
	return scopedPolicy{inner: pol, scope: scope}
}

func (p scopedPolicy) Check(ctx context.Context, req policy.ToolRequest) (policy.Decision, error) {
	if ToolPluginName(req.Tool) != p.scope {
		return policy.Decision{Action: policy.Allow}, nil
	}
	unwrapped := UnwrapTool(req.Tool)
	dec, err := p.inner.Check(ctx, policy.ToolRequest{Tool: unwrapped, Input: req.Input})
	if err != nil {
		return dec, err
	}
	if dec.Action == policy.Modify && dec.Modified != nil && dec.Modified.Tool != nil && dec.Modified.Tool.Spec().Name == unwrapped.Spec().Name {
		modified := *dec.Modified
		modified.Tool = rewrapModifiedTool(req.Tool, dec.Modified.Tool)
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
	if r == nil || scope == "" || isScopedResolver(r) {
		return r
	}
	base := scopedResolver{inner: r, scope: scope, namespace: namespace, maxLen: maxLen}
	if dyn, ok := r.(tools.DynamicResolver); ok {
		return dynamicScopedResolver{scopedResolver: base, dynamic: dyn}
	}
	return base
}

func isScopedResolver(r tools.Resolver) bool {
	switch r.(type) {
	case scopedResolver, dynamicScopedResolver:
		return true
	default:
		return false
	}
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
		return TagTool(t, r.scope), nil
	}
	return r.resolveNamespaced(ctx, name)
}

func (r scopedResolver) resolveNamespaced(ctx context.Context, name string) (tools.Tool, error) {
	idPart, apiPart, hasSep := SplitToolName(name)
	if !hasSep || !matchesPluginIdentifier(idPart, r.scope) {
		return nil, nil
	}
	if !strings.HasPrefix(apiPart, ToolNameHashPrefix) {
		t, err := r.inner.Resolve(ctx, apiPart)
		if err != nil || t == nil {
			return t, err
		}
		return MangleToolWithMaxLen(t, r.scope, r.maxLen), nil
	}
	ts, err := listResolverTurn(ctx, r.inner)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if t == nil {
			continue
		}
		wrapped := MangleToolWithMaxLen(t, r.scope, r.maxLen)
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
			out = append(out, MangleToolWithMaxLen(t, r.scope, r.maxLen))
			continue
		}
		out = append(out, TagTool(t, r.scope))
	}
	return out
}
