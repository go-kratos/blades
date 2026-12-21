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
	// DefaultPluginName is the default plugin identifier for progressive skill loading.
	DefaultPluginName = "skills"
	// PluginName aliases DefaultPluginName.
	PluginName = DefaultPluginName
)

// Option customizes a skills Plugin.
type Option func(*pluginConfig)

type pluginConfig struct {
	name    string
	toolset toolsetConfig
}

func defaultPluginConfig() pluginConfig {
	return pluginConfig{
		name:    DefaultPluginName,
		toolset: defaultToolsetConfig(),
	}
}

// WithName overrides the plugin's Name() (defaults to DefaultPluginName, "skills").
// Setting distinct names allows registering multiple independent skill catalogs on one Agent.
func WithName(name string) Option {
	return func(c *pluginConfig) {
		c.name = name
	}
}

// WithListToolName overrides the list-skills tool name (defaults to DefaultListSkillsToolName, "list_skills").
func WithListToolName(name string) Option {
	return func(c *pluginConfig) {
		c.toolset.listToolName = name
	}
}

// WithLoadToolName overrides the load-skill tool name (defaults to DefaultLoadSkillToolName, "load_skill").
func WithLoadToolName(name string) Option {
	return func(c *pluginConfig) {
		c.toolset.loadToolName = name
	}
}

// WithLoadResourceToolName overrides the load-skill-resource tool name (defaults to DefaultLoadSkillResourceToolName, "load_skill_resource").
func WithLoadResourceToolName(name string) Option {
	return func(c *pluginConfig) {
		c.toolset.loadResourceToolName = name
	}
}

// WithSystemInstruction overrides the default skill discovery instruction prepended ahead of <available_skills>.
func WithSystemInstruction(instruction string) Option {
	return func(c *pluginConfig) {
		c.toolset.systemInstruction = instruction
		c.toolset.customInstruction = true
	}
}

// Plugin adapts a set of Skills into a Blades capability plugin.
type Plugin struct {
	plugin.Base
	cfg     pluginConfig
	skills  []Skill
	toolset *Toolset
	err     error
}

var (
	_ plugin.Plugin         = (*Plugin)(nil)
	_ plugin.Validator      = (*Plugin)(nil)
	_ plugin.Merger         = (*Plugin)(nil)
	_ plugin.Runner         = (*Plugin)(nil)
	_ plugin.PromptProvider = (*Plugin)(nil)
	_ plugin.ToolProvider   = (*Plugin)(nil)
	_ plugin.TurnPlanner    = (*Plugin)(nil)
)

// NewPlugin wraps a slice of Skills as a configurable blades plugin.
// Validation errors are surfaced during blades.NewAgent / blades.Fork via Validate().
func NewPlugin(skillList []Skill, opts ...Option) *Plugin {
	cfg := defaultPluginConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return compileSkillsPlugin(skillList, cfg)
}

func compileSkillsPlugin(skillList []Skill, cfg pluginConfig) *Plugin {
	p := &Plugin{
		Base: plugin.NewBase(DefaultPluginName),
		cfg:  cfg,
	}
	p.cfg.name = strings.TrimSpace(cfg.name)
	if p.cfg.name == "" {
		p.SetName("")
		p.err = errors.New("skills: plugin name must not be empty")
		return p
	}
	p.SetName(p.cfg.name)

	cleaned := make([]Skill, 0, len(skillList))
	for _, s := range skillList {
		if s != nil {
			cleaned = append(cleaned, s)
		}
	}
	toolset, err := newToolsetWithConfig(cleaned, p.cfg.toolset)
	p.skills = cleaned
	p.toolset = toolset
	p.err = err
	return p
}

// Name returns the configured plugin identifier (defaults to DefaultPluginName, "skills").
func (p *Plugin) Name() string {
	if p == nil {
		return DefaultPluginName
	}
	return p.Base.Name()
}

// ListToolName returns the configured list-skills tool name.
func (p *Plugin) ListToolName() string {
	if p == nil || p.toolset == nil {
		return DefaultListSkillsToolName
	}
	return p.toolset.listToolName()
}

// LoadToolName returns the configured load-skill tool name.
func (p *Plugin) LoadToolName() string {
	if p == nil || p.toolset == nil {
		return DefaultLoadSkillToolName
	}
	return p.toolset.loadToolName()
}

// LoadResourceToolName returns the configured load-skill-resource tool name.
func (p *Plugin) LoadResourceToolName() string {
	if p == nil || p.toolset == nil {
		return DefaultLoadSkillResourceToolName
	}
	return p.toolset.loadResourceToolName()
}

// Validate returns any plugin name, tool name, frontmatter, duplicate-name, or allowed-tools error.
func (p *Plugin) Validate() error {
	if p == nil {
		return nil
	}
	return p.err
}

// Toolset returns the compiled skill Toolset, or nil when validation failed.
func (p *Plugin) Toolset() *Toolset {
	if p == nil {
		return nil
	}
	return p.toolset
}

// Merge combines two skills.Plugin registrations sharing the same Name() (such as base + Fork WithSkills).
func (p *Plugin) Merge(other plugin.Plugin) (plugin.Plugin, error) {
	o, ok := other.(*Plugin)
	if !ok {
		return nil, fmt.Errorf("skills: cannot merge %T into *skills.Plugin", other)
	}
	var (
		combined []Skill
		cfg      = defaultPluginConfig()
	)
	if p != nil {
		if p.err != nil {
			return nil, p.err
		}
		cfg = p.cfg
		combined = append(combined, slices.Clone(p.skills)...)
	}
	if o != nil {
		if o.err != nil {
			return nil, o.err
		}
		if p != nil && (p.ListToolName() != o.ListToolName() || p.LoadToolName() != o.LoadToolName() || p.LoadResourceToolName() != o.LoadResourceToolName()) {
			return nil, fmt.Errorf("skills: cannot merge plugins %q with conflicting tool names", p.Name())
		}
		combined = append(combined, o.skills...)
	}
	merged := compileSkillsPlugin(combined, cfg)
	if merged.err != nil {
		return nil, merged.err
	}
	return merged, nil
}

// Prompt returns the system prompt builder containing the compact <available_skills> catalog.
func (p *Plugin) Prompt() prompt.Builder {
	if p == nil || p.toolset == nil {
		return nil
	}
	instruction := p.toolset.Instruction()
	if instruction == "" {
		return nil
	}
	return prompt.Text(instruction)
}

// Tools returns fresh core skill tools (list_skills, load_skill, load_skill_resource).
func (p *Plugin) Tools() []tools.Tool {
	if p == nil || p.toolset == nil {
		return nil
	}
	return p.toolset.Tools()
}

// PlanTurn computes skill disclosure from visible messages when used without NewRun.
func (p *Plugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	if p == nil || p.toolset == nil || len(p.skills) == 0 {
		return plugin.TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	return planDisclosureTurn(p.toolset.NewRuntime(), turn), nil
}

// NewRun creates isolated skill disclosure state for a single Agent.Run invocation.
func (p *Plugin) NewRun(_ context.Context) (plugin.Plugin, error) {
	if p == nil {
		return p, nil
	}
	if p.err != nil {
		return nil, p.err
	}
	if p.toolset == nil || len(p.skills) == 0 {
		return &runPlugin{Plugin: p}, nil
	}
	return &runPlugin{
		Plugin:  p,
		runtime: p.toolset.NewRuntime(),
	}, nil
}

type runPlugin struct {
	*Plugin
	runtime *Runtime
}

func (r *runPlugin) Tools() []tools.Tool {
	if r == nil || r.runtime == nil {
		return nil
	}
	return r.runtime.Tools()
}

func (r *runPlugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	if r == nil || r.runtime == nil {
		return plugin.TurnPlan{Tools: turn.Tools, Resolver: turn.Resolver}, nil
	}
	return planDisclosureTurn(r.runtime, turn), nil
}

func planDisclosureTurn(rt *Runtime, turn plugin.TurnContext) plugin.TurnPlan {
	disclosure := rt.DisclosureFromMessages(turn.Messages)
	return plugin.TurnPlan{
		Tools:    disclosure.FilterTools(turn.Tools),
		Resolver: disclosure.FilterResolver(turn.Resolver),
		Anchors:  disclosure.ToolAnchors(turn.Tools),
	}
}
