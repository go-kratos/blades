package skills

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

const (
	DefaultPluginName = "skills"
	PluginName        = DefaultPluginName
)

type Option func(*pluginConfig)

type pluginConfig struct {
	name           string
	toolset        toolsetConfig
	namespaceTools bool
	toolNameMaxLen int
}

func defaultPluginConfig() pluginConfig {
	return pluginConfig{
		name:           DefaultPluginName,
		toolset:        defaultToolsetConfig(),
		toolNameMaxLen: plugin.DefaultToolNameMaxLength,
	}
}

func WithName(name string) Option {
	return func(c *pluginConfig) {
		c.name = name
	}
}

func WithListToolName(name string) Option {
	return func(c *pluginConfig) {
		c.toolset.listToolName = name
	}
}

func WithLoadToolName(name string) Option {
	return func(c *pluginConfig) {
		c.toolset.loadToolName = name
	}
}

func WithLoadResourceToolName(name string) Option {
	return func(c *pluginConfig) {
		c.toolset.loadResourceToolName = name
	}
}

func WithSystemInstruction(instruction string) Option {
	return func(c *pluginConfig) {
		c.toolset.systemInstruction = instruction
		c.toolset.customInstruction = true
	}
}

func WithToolNameMaxLength(maxLen int) Option {
	return func(c *pluginConfig) {
		if maxLen < 0 {
			maxLen = 0
		}
		c.toolNameMaxLen = maxLen
	}
}

type Plugin struct {
	plugin.Base
	cfg         pluginConfig
	skills      []Skill
	toolset     *Toolset
	instruction string
	err         error
}

var (
	_ plugin.Plugin                    = (*Plugin)(nil)
	_ plugin.Compiler                  = (*Plugin)(nil)
	_ plugin.ToolNameMaxLengthProvider = (*Plugin)(nil)
	_ plugin.Validator                 = (*Plugin)(nil)
	_ plugin.Merger                    = (*Plugin)(nil)
	_ plugin.Runner                    = (*Plugin)(nil)
	_ plugin.PromptProvider            = (*Plugin)(nil)
	_ plugin.ToolProvider              = (*Plugin)(nil)
	_ plugin.TurnPlanner               = (*Plugin)(nil)
)

func NewPlugin(skillList []Skill, opts ...Option) *Plugin {
	cfg := defaultPluginConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	return compileSkillsPlugin(skillList, cfg)
}

func compileSkillsPlugin(skillList []Skill, cfg pluginConfig) *Plugin {
	cfg.name = strings.TrimSpace(cfg.name)
	p := &Plugin{
		Base:    plugin.NewBase(cfg.name),
		cfg:     cfg,
		toolset: &Toolset{cfg: cfg.toolset},
	}
	if cfg.name == "" {
		p.err = errors.New("skills: plugin name must not be empty")
		return p
	}

	cleaned := make([]Skill, 0, len(skillList))
	for _, s := range skillList {
		if s != nil {
			cleaned = append(cleaned, s)
		}
	}
	p.skills = cleaned
	toolset, err := newToolsetWithConfig(cleaned, cfg.toolset)
	if err != nil {
		p.err = err
		return p
	}
	p.toolset = toolset
	if len(toolset.skills) > 0 {
		p.instruction = buildSkillToolsetInstructionWithTools(
			toolset.cfg,
			toolset.skills,
			p.wireToolName(toolset.cfg.loadToolName),
			p.wireToolName(toolset.cfg.loadResourceToolName),
		)
	}
	return p
}

func (p *Plugin) wireToolName(toolName string) string {
	if !p.cfg.namespaceTools {
		return toolName
	}
	return plugin.MangleToolNameWithMaxLen(p.Name(), toolName, p.cfg.toolNameMaxLen)
}

func (p *Plugin) ListToolName() string { return p.toolset.cfg.listToolName }

func (p *Plugin) LoadToolName() string { return p.toolset.cfg.loadToolName }

func (p *Plugin) LoadResourceToolName() string { return p.toolset.cfg.loadResourceToolName }

func (p *Plugin) ToolNameMaxLength() int { return p.cfg.toolNameMaxLen }

func (p *Plugin) Compile(ctx plugin.CompileContext) plugin.Plugin {
	ns := ctx.Enabled(plugin.FeatureToolNamespace)
	if p.cfg.namespaceTools == ns {
		return p
	}
	nextCfg := p.cfg
	nextCfg.namespaceTools = ns
	return compileSkillsPlugin(p.skills, nextCfg)
}

func (p *Plugin) Validate() error { return p.err }

func (p *Plugin) Toolset() *Toolset { return p.toolset }

func (p *Plugin) Merge(other plugin.Plugin) (plugin.Plugin, error) {
	o, ok := other.(*Plugin)
	if !ok {
		return nil, fmt.Errorf("skills: cannot merge %T into *skills.Plugin", other)
	}
	if p.err != nil {
		return nil, p.err
	}
	if o.err != nil {
		return nil, o.err
	}
	mergedCfg, err := mergeSkillsPluginConfig(p.Name(), p.cfg, o.cfg)
	if err != nil {
		return nil, err
	}
	combined := append(slices.Clone(p.skills), o.skills...)
	merged := compileSkillsPlugin(combined, mergedCfg)
	if merged.err != nil {
		return nil, merged.err
	}
	return merged, nil
}

func mergeSkillsPluginConfig(name string, base, other pluginConfig) (pluginConfig, error) {
	if base.toolset.listToolName != other.toolset.listToolName ||
		base.toolset.loadToolName != other.toolset.loadToolName ||
		base.toolset.loadResourceToolName != other.toolset.loadResourceToolName {
		return pluginConfig{}, fmt.Errorf("skills: cannot merge plugins %q with conflicting tool names", name)
	}
	if base.toolset.customInstruction && other.toolset.customInstruction &&
		base.toolset.systemInstruction != other.toolset.systemInstruction {
		return pluginConfig{}, fmt.Errorf("skills: cannot merge plugins %q with conflicting system instructions", name)
	}
	if !base.toolset.customInstruction && other.toolset.customInstruction {
		base.toolset.customInstruction = true
		base.toolset.systemInstruction = other.toolset.systemInstruction
	}
	if base.toolNameMaxLen != other.toolNameMaxLen {
		if base.toolNameMaxLen != plugin.DefaultToolNameMaxLength && other.toolNameMaxLen != plugin.DefaultToolNameMaxLength {
			return pluginConfig{}, fmt.Errorf("skills: cannot merge plugins %q with conflicting tool name max lengths", name)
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

func (p *Plugin) Tools() []tools.Tool { return p.toolset.Tools() }

func (p *Plugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	return p.planDisclosureTurn(p.newPluginRuntime(), turn), nil
}

func (p *Plugin) NewRun(_ context.Context) (plugin.Plugin, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &runPlugin{
		Plugin:  p,
		runtime: p.newPluginRuntime(),
	}, nil
}

func (p *Plugin) newPluginRuntime() *Runtime {
	rt := p.toolset.NewRuntime()
	if p.cfg.namespaceTools {
		rt.pluginName = p.Name()
		rt.toolNameMaxLen = p.cfg.toolNameMaxLen
	}
	return rt
}

type runPlugin struct {
	*Plugin
	runtime *Runtime
}

func (r *runPlugin) Tools() []tools.Tool { return r.runtime.Tools() }

func (r *runPlugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	return r.planDisclosureTurn(r.runtime, turn), nil
}

func (p *Plugin) planDisclosureTurn(rt *Runtime, turn plugin.TurnContext) plugin.TurnPlan {
	disclosure := rt.DisclosureFromMessages(turn.Messages)
	return plugin.TurnPlan{
		Tools:    disclosure.FilterTools(turn.Tools),
		Resolver: disclosure.FilterResolver(turn.Resolver),
		Anchors:  disclosure.ToolAnchors(turn.Tools),
	}
}
