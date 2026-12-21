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
	return p
}

// ListToolName returns the configured list-skills tool name.
func (p *Plugin) ListToolName() string { return p.toolset.cfg.listToolName }

// LoadToolName returns the configured load-skill tool name.
func (p *Plugin) LoadToolName() string { return p.toolset.cfg.loadToolName }

// LoadResourceToolName returns the configured load-skill-resource tool name.
func (p *Plugin) LoadResourceToolName() string { return p.toolset.cfg.loadResourceToolName }

// Validate returns any plugin name, tool name, frontmatter, duplicate-name, or allowed-tools error.
func (p *Plugin) Validate() error { return p.err }

// Toolset returns the compiled skill Toolset.
func (p *Plugin) Toolset() *Toolset { return p.toolset }

// Merge combines two skills.Plugin registrations sharing the same Name() (such as base + Fork WithSkills).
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
	if p.ListToolName() != o.ListToolName() || p.LoadToolName() != o.LoadToolName() || p.LoadResourceToolName() != o.LoadResourceToolName() {
		return nil, fmt.Errorf("skills: cannot merge plugins %q with conflicting tool names", p.Name())
	}
	combined := append(slices.Clone(p.skills), o.skills...)
	merged := compileSkillsPlugin(combined, p.cfg)
	if merged.err != nil {
		return nil, merged.err
	}
	return merged, nil
}

// Prompt returns the system prompt builder containing the compact <available_skills> catalog.
func (p *Plugin) Prompt() prompt.Builder {
	instruction := p.toolset.Instruction()
	if instruction == "" {
		return nil
	}
	return prompt.Text(instruction)
}

// Tools returns fresh core skill tools (list_skills, load_skill, load_skill_resource).
func (p *Plugin) Tools() []tools.Tool { return p.toolset.Tools() }

// PlanTurn computes skill disclosure from visible messages when used without NewRun.
func (p *Plugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
	return planDisclosureTurn(p.toolset.NewRuntime(), turn), nil
}

// NewRun creates isolated skill disclosure state for a single Agent.Run invocation.
func (p *Plugin) NewRun(_ context.Context) (plugin.Plugin, error) {
	if p.err != nil {
		return nil, p.err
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

func (r *runPlugin) Tools() []tools.Tool { return r.runtime.Tools() }

func (r *runPlugin) PlanTurn(_ context.Context, turn plugin.TurnContext) (plugin.TurnPlan, error) {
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
