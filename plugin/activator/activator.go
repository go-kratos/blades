package activator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/prompt"
	"github.com/go-kratos/blades/tools"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	DefaultPluginName = "activator"
	DefaultToolName   = "activate_plugins"

	PluginName              = DefaultPluginName
	ToolActivatePluginsName = DefaultToolName
)

func PluginFromTool(t tools.Tool) plugin.Plugin {
	if t == nil {
		return nil
	}
	spec := t.Spec()
	return plugin.New(
		spec.Name,
		plugin.WithDescription(spec.Description),
		plugin.WithTools(t),
	)
}

func PluginsFromTools(toolList ...tools.Tool) []plugin.Plugin {
	plugins := make([]plugin.Plugin, 0, len(toolList))
	for _, t := range toolList {
		if p := PluginFromTool(t); p != nil {
			plugins = append(plugins, p)
		}
	}
	return plugins
}

type Option func(*config)

type config struct {
	name               string
	toolName           string
	systemInstruction  string
	customInstruction  bool
	anchorInstructions bool
	inlineTools        bool
	namespaceTools     bool
	toolNameMaxLen     int
}

func WithName(name string) Option {
	return func(c *config) {
		c.name = name
	}
}

func WithToolName(toolName string) Option {
	return func(c *config) {
		c.toolName = toolName
	}
}

func WithSystemInstruction(instruction string) Option {
	return func(c *config) {
		c.systemInstruction = instruction
		c.customInstruction = true
	}
}

// WithAnchorInstructions includes target instructions in tool anchors.
// When InlineTools is also enabled, the result omits instructions only for
// targets that disclose tools. Prompt-only targets keep their instructions.
// Leave this off if the provider may ignore the anchors.
func WithAnchorInstructions(enabled bool) Option {
	return func(c *config) {
		c.anchorInstructions = enabled
	}
}

func WithToolNameMaxLength(maxLen int) Option {
	return func(c *config) {
		if maxLen < 0 {
			maxLen = 0
		}
		c.toolNameMaxLen = maxLen
	}
}

// Plugin is the standard activator with an XML catalog in the first user message.
type Plugin struct {
	plugin.Base
	*Engine
	instruction string
	catalogXML  string
}

var (
	_ plugin.Plugin                    = (*Plugin)(nil)
	_ plugin.Compiler                  = (*Plugin)(nil)
	_ plugin.ToolNameMaxLengthProvider = (*Plugin)(nil)
	_ plugin.Validator                 = (*Plugin)(nil)
	_ plugin.Merger                    = (*Plugin)(nil)
	_ plugin.Runner                    = (*Plugin)(nil)
	_ plugin.PromptProvider            = (*Plugin)(nil)
	_ plugin.ContextProvider           = (*Plugin)(nil)
	_ plugin.ToolProvider              = (*Plugin)(nil)
	_ plugin.PolicyProvider            = (*Plugin)(nil)
	_ plugin.HookProvider              = (*Plugin)(nil)
	_ plugin.TurnPlanner               = (*Plugin)(nil)
)

func NewPlugin(plugins []plugin.Plugin, opts ...Option) *Plugin {
	return New(plugins, opts...)
}

func defaultConfig() config {
	return config{
		name:           DefaultPluginName,
		toolName:       DefaultToolName,
		toolNameMaxLen: plugin.DefaultToolNameMaxLength,
	}
}

func New(plugins []plugin.Plugin, opts ...Option) *Plugin {
	return newPlugin(NewEngine(plugins, opts...))
}

func newPlugin(engine *Engine) *Plugin {
	p := &Plugin{Base: plugin.NewBase(engine.cfg.name), Engine: engine}
	if engine.err == nil && len(engine.targets) > 0 {
		p.instruction = resolveSystemInstruction(engine.cfg, engine.WireToolName())
		p.catalogXML = FormatPluginsAsXMLWithTool(engine.Catalog(), engine.WireToolName())
	}
	return p
}

func (p *Plugin) Compile(ctx plugin.CompileContext) plugin.Plugin {
	engine := p.Engine.Compile(ctx)
	if engine == p.Engine {
		return p
	}
	return newPlugin(engine)
}

func (p *Plugin) NewRun(ctx context.Context) (plugin.Plugin, error) {
	engine, err := p.Engine.NewRun(ctx)
	if err != nil {
		return nil, err
	}
	if engine == p.Engine {
		return p, nil
	}
	return newPlugin(engine), nil
}

func (p *Plugin) Merge(other plugin.Plugin) (plugin.Plugin, error) {
	o, ok := other.(*Plugin)
	if !ok {
		return nil, fmt.Errorf("activator: cannot merge %T into *activator.Plugin", other)
	}
	engine, err := p.Engine.Merge(o.Engine)
	if err != nil {
		return nil, err
	}
	return newPlugin(engine), nil
}

func resolveSystemInstruction(cfg config, wireToolName string) string {
	if cfg.customInstruction {
		return strings.TrimSpace(cfg.systemInstruction)
	}
	return defaultSystemInstruction(wireToolName)
}

func (p *Plugin) Prompt() prompt.Builder {
	if p.instruction == "" {
		return nil
	}
	return prompt.Text(p.instruction)
}

func (p *Plugin) ContextInjector() plugin.ContextInjector {
	return plugin.FirstUserText(p.catalogXML)
}

type activatePluginsTool struct {
	state State
}

func (t activatePluginsTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        t.state.engine.ToolName(),
		Description: "Activate one or more plugins from <available_plugins> to load instructions, tools, or both for the next turn.",
		InputSchema: &jsonschema.Schema{
			Type:     "object",
			Required: []string{"identifiers", "reason"},
			Properties: map[string]*jsonschema.Schema{
				"identifiers": {
					Type:        "array",
					Description: "Array of plugin identifiers from <available_plugins> to activate.",
					Items:       &jsonschema.Schema{Type: "string"},
				},
				"reason": {
					Type:        "string",
					Description: "Concise explanation of why these plugins are needed.",
				},
			},
		},
	}
}

type activatePluginsRequest struct {
	Identifiers []string `json:"identifiers"`
	Reason      string   `json:"reason"`
}

func (t activatePluginsTool) Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	var req activatePluginsRequest
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, fmt.Errorf("invalid %s arguments: %w", t.state.engine.WireToolName(), err)
	}

	out, err := t.state.Activate(ctx, req.Identifiers)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("marshal %s result: %w", t.state.engine.WireToolName(), err)
	}
	return tools.TextResult(string(encoded)), nil
}
