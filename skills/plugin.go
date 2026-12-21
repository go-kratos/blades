package skills

import (
	"context"
	"fmt"
	"slices"

	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
)

// PluginName is the canonical plugin identifier for progressive skill loading.
const PluginName = "skills"

// Plugin adapts a set of Skills into a Blades capability plugin.
type Plugin struct {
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

// NewPlugin wraps zero or more Skills as a blades plugin. Validation errors are
// surfaced during blades.NewAgent / blades.Fork via Validate().
func NewPlugin(skillList ...Skill) *Plugin {
	cleaned := make([]Skill, 0, len(skillList))
	for _, s := range skillList {
		if s != nil {
			cleaned = append(cleaned, s)
		}
	}
	toolset, err := NewToolset(cleaned)
	return &Plugin{
		skills:  cleaned,
		toolset: toolset,
		err:     err,
	}
}

// Name returns the canonical skills plugin name.
func (p *Plugin) Name() string { return PluginName }

// Validate returns any frontmatter, duplicate-name, or allowed-tools pattern error.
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

// Merge combines two skills.Plugin registrations (such as base + Fork WithSkills).
func (p *Plugin) Merge(other plugin.Plugin) (plugin.Plugin, error) {
	o, ok := other.(*Plugin)
	if !ok {
		return nil, fmt.Errorf("skills: cannot merge %T into *skills.Plugin", other)
	}
	var combined []Skill
	if p != nil {
		if p.err != nil {
			return nil, p.err
		}
		combined = append(combined, slices.Clone(p.skills)...)
	}
	if o != nil {
		combined = append(combined, o.skills...)
	}
	merged := NewPlugin(combined...)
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
