package plugin

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

// ErrEmptyPluginName is returned when a registered plugin has a blank Name().
var ErrEmptyPluginName = errors.New("plugin: name must not be empty")

// Compile merges compatible same-named plugins, rejects duplicate non-mergeable
// names, and validates every configured plugin at agent construction / fork time.
func Compile(plugins []Plugin) ([]Plugin, error) {
	if len(plugins) == 0 {
		return nil, nil
	}
	compiled := make([]Plugin, 0, len(plugins))
	indexByName := make(map[string]int, len(plugins))

	for _, p := range plugins {
		if p == nil {
			continue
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

// StartRun creates isolated per-run plugin instances for plugins implementing Runner.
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

// CollectPrompts gathers non-nil prompt builders contributed by plugins in order.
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

// SystemPromptSection builds a single LobeHub-style <tools> XML prompt section
// wrapping each active plugin's Prompt() in <tool name="..."><tool.instructions>...</tool.instructions></tool>
// (or <tool name="...">description</tool> when only Describer is set).
func SystemPromptSection(plugins []Plugin) prompt.Section {
	return func(ctx context.Context) ([]content.Part, error) {
		rendered, err := FormatSystemPromptXML(ctx, plugins)
		if err != nil || rendered == "" {
			return nil, err
		}
		return []content.Part{content.Text{Text: rendered}}, nil
	}
}

// FormatSystemPromptXML renders plugin instructions and descriptions as a
// LobeHub-style <tools description="The tools you can use below"> XML block.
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

// InjectFirstUserPrompts prepends any FirstUserPromptProvider sections from
// plugins onto a shallow copy of the first model.RoleUser message in messages
// (never mutating stored session messages).
func InjectFirstUserPrompts(ctx context.Context, plugins []Plugin, messages []*model.Message) ([]*model.Message, error) {
	prefix, err := buildFirstUserPrefix(ctx, plugins)
	if err != nil || prefix == "" {
		return messages, err
	}
	firstIdx := firstUserMessageIndex(messages)
	if firstIdx < 0 {
		return messages, nil
	}
	cloned := slices.Clone(messages)
	updated := *messages[firstIdx]
	updated.Parts = prependTextPart(messages[firstIdx].Parts, prefix)
	cloned[firstIdx] = &updated
	return cloned, nil
}

func buildFirstUserPrefix(ctx context.Context, plugins []Plugin) (string, error) {
	var parts []content.Part
	for _, p := range plugins {
		fp, ok := p.(FirstUserPromptProvider)
		if !ok || fp.FirstUserPrompt() == nil {
			continue
		}
		built, err := fp.FirstUserPrompt().Build(ctx)
		if err != nil {
			return "", err
		}
		parts = append(parts, built...)
	}
	if len(parts) == 0 {
		return "", nil
	}
	return prompt.JoinText(parts)
}

func firstUserMessageIndex(messages []*model.Message) int {
	for i, msg := range messages {
		if msg != nil && msg.Role == model.RoleUser {
			return i
		}
	}
	return -1
}

func prependTextPart(parts []content.Part, prefix string) []content.Part {
	if len(parts) > 0 {
		if first, ok := parts[0].(content.Text); ok {
			out := slices.Clone(parts)
			if first.Text == "" {
				out[0] = content.Text{Text: prefix}
				return out
			}
			out[0] = content.Text{Text: prefix + "\n\n" + first.Text}
			return out
		}
	}
	out := make([]content.Part, 0, 1+len(parts))
	out = append(out, content.Text{Text: prefix})
	out = append(out, parts...)
	return out
}

// CollectTools gathers plugin-owned tools, defaulting empty Schedule.Scope on
// ScheduledTools to the owning plugin's Name().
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
			out = append(out, tools.DefaultScheduleScope(t, scope))
		}
	}
	return out
}

// CollectResolver chains the agent's base resolver with any plugin resolvers,
// scoping scheduled plugin tools to their owning plugin's Name().
func CollectResolver(base tools.Resolver, plugins []Plugin) tools.Resolver {
	resolvers := make([]tools.Resolver, 0, 1+len(plugins))
	resolvers = append(resolvers, base)
	for _, p := range plugins {
		if rp, ok := p.(ResolverProvider); ok {
			resolvers = append(resolvers, scopeResolver(rp.Resolver(), p.Name()))
		}
	}
	return ChainResolvers(resolvers...)
}

// CollectPolicy chains plugin policies ahead of the agent's own policy.
func CollectPolicy(agentPolicy policy.Policy, plugins []Plugin) policy.Policy {
	policies := make([]policy.Policy, 0, len(plugins)+1)
	for _, p := range plugins {
		if pp, ok := p.(PolicyProvider); ok {
			policies = append(policies, pp.Policy())
		}
	}
	policies = append(policies, agentPolicy)
	return ChainPolicies(policies...)
}

// ChainPolicies combines zero or more policy.Policy instances, skipping nil entries.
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

// CollectHooks returns plugin hooks followed by agent hooks so user-supplied
// observer/rewrite hooks see plugin mutations cleanly.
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

// PlanTurn runs all TurnPlanner plugins sequentially, composing visible tools,
// turn-scoped resolvers, and inline ToolAnchors.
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
	return TurnPlan{
		Tools:    cur.Tools,
		Resolver: cur.Resolver,
		Anchors: model.ToolAnchors{
			Anchors: anchors,
			Notice:  notice,
		},
	}, nil
}

// ChainResolvers combines zero or more tools.Resolvers in order. If any child
// implements tools.DynamicResolver, the returned resolver also implements
// tools.DynamicResolver. When a resolver returns tools.ErrResolveFeedback,
// later resolvers still get a chance to resolve the tool before the feedback
// error is surfaced.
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

// ChainHooks combines zero or more hook.Hooks into a single Hook executed in order.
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

type scopedResolver struct {
	inner tools.Resolver
	scope string
}

type dynamicScopedResolver struct {
	scopedResolver
	dynamic tools.DynamicResolver
}

func scopeResolver(r tools.Resolver, scope string) tools.Resolver {
	if r == nil || scope == "" {
		return r
	}
	base := scopedResolver{inner: r, scope: scope}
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
	return scopeTools(ts, r.scope), nil
}

func (r scopedResolver) Resolve(ctx context.Context, name string) (tools.Tool, error) {
	t, err := r.inner.Resolve(ctx, name)
	if err != nil || t == nil {
		return t, err
	}
	return tools.DefaultScheduleScope(t, r.scope), nil
}

func (r dynamicScopedResolver) ListTurn(ctx context.Context) ([]tools.Tool, error) {
	ts, err := r.dynamic.ListTurn(ctx)
	if err != nil {
		return nil, err
	}
	return scopeTools(ts, r.scope), nil
}

func scopeTools(ts []tools.Tool, scope string) []tools.Tool {
	if len(ts) == 0 {
		return ts
	}
	out := make([]tools.Tool, 0, len(ts))
	for _, t := range ts {
		if t != nil {
			out = append(out, tools.DefaultScheduleScope(t, scope))
		}
	}
	return out
}
