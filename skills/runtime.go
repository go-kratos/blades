package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/tools"
)

// Runtime owns the skill disclosure state for one agent run.
type Runtime struct {
	toolset        *Toolset
	tools          []tools.Tool
	pluginName     string
	toolNameMaxLen int
}

// Disclosure is an immutable view of the tools visible at one model or tool wave.
type Disclosure struct {
	toolset   *Toolset
	loaded    map[string]struct{}
	loadOrder []skillLoadAnchor
}

type skillLoadAnchor struct {
	skillName  string
	toolCallID string
}

// NewRuntime creates isolated disclosure state for one agent run.
func (t *Toolset) NewRuntime() *Runtime {
	runtime := &Runtime{toolset: t}
	if t == nil || len(t.skills) == 0 {
		return runtime
	}
	runtime.tools = []tools.Tool{
		listSkillsTool{runtime: runtime},
		loadSkillTool{runtime: runtime},
		loadSkillResourceTool{runtime: runtime},
	}
	return runtime
}

// Tools returns the core skill tools bound to this runtime.
func (r *Runtime) Tools() []tools.Tool {
	return append([]tools.Tool(nil), r.tools...)
}

// DisclosureFromMessages derives an immutable disclosure view from successful
// load_skill results in the exact model context. Stale results from a different
// Skill definition are ignored.
func (r *Runtime) DisclosureFromMessages(messages []*model.Message) Disclosure {
	disclosure := Disclosure{loaded: make(map[string]struct{})}
	if r == nil || r.toolset == nil {
		return disclosure
	}
	disclosure.toolset = r.toolset
	for _, message := range messages {
		if message == nil || message.Role != model.RoleTool {
			continue
		}
		for _, part := range message.Parts {
			result, ok := part.(content.ToolResult)
			if !ok || result.IsError || !r.matchesLoadToolName(result.Name) {
				continue
			}
			if name, ok := r.restorableSkill(result.Parts); ok {
				if _, exists := disclosure.loaded[name]; !exists {
					disclosure.loaded[name] = struct{}{}
					if result.ID != "" {
						disclosure.loadOrder = append(disclosure.loadOrder, skillLoadAnchor{
							skillName:  name,
							toolCallID: result.ID,
						})
					}
				}
			}
		}
	}
	return disclosure
}

func (r *Runtime) matchesLoadToolName(callName string) bool {
	loadName := r.toolset.cfg.loadToolName
	if r.pluginName == "" {
		return callName == loadName
	}
	return plugin.MatchesToolCallNameWithMaxLen(callName, r.pluginName, loadName, r.toolNameMaxLen)
}

func (r *Runtime) restorableSkill(parts []content.Part) (string, bool) {
	for _, part := range parts {
		textPart, ok := part.(content.Text)
		if !ok {
			continue
		}
		var loaded struct {
			Name         string `json:"skill_name"`
			Instructions string `json:"instructions"`
			Frontmatter  struct {
				AllowedTools string `json:"allowed-tools"`
			} `json:"frontmatter"`
		}
		if err := json.Unmarshal([]byte(textPart.Text), &loaded); err != nil {
			continue
		}
		entry, found := r.toolset.skillByName[loaded.Name]
		if !found || loaded.Instructions != entry.skill.Instruction() {
			continue
		}
		if loaded.Frontmatter.AllowedTools != entry.frontmatter.AllowedTools {
			continue
		}
		return loaded.Name, true
	}
	return "", false
}

// FilterTools removes skill-gated tools that have not been disclosed yet.
func (d Disclosure) FilterTools(allTools []tools.Tool) []tools.Tool {
	visible := make([]tools.Tool, 0, len(allTools))
	for _, tool := range allTools {
		if tool != nil && d.allowsToolInstance(tool) {
			tool = plugin.RewriteInnerTool(tool, func(inner tools.Tool) tools.Tool {
				if resourceTool, ok := inner.(loadSkillResourceTool); ok && resourceTool.runtime.toolset == d.toolset {
					resourceTool.disclosure = d
					return resourceTool
				}
				return inner
			})
			visible = append(visible, tool)
		}
	}
	return visible
}

func (d Disclosure) hasLoadedSkill(name string) bool {
	_, loaded := d.loaded[name]
	return loaded
}

func (d Disclosure) allowsToolInstance(t tools.Tool) bool {
	wireName := t.Spec().Name
	origName := plugin.OriginalToolName(t)
	if d.toolset == nil || d.isCoreToolName(wireName) || d.isCoreToolName(origName) {
		return true
	}
	if !d.matchesPatterns(wireName, origName, d.toolset.gatedToolPatterns) {
		return true
	}
	for skillName := range d.loaded {
		if d.matchesPatterns(wireName, origName, d.toolset.toolPatternsBySkill[skillName]) {
			return true
		}
	}
	return false
}

// AllowsTool reports whether a tool is visible in this disclosure snapshot.
func (d Disclosure) AllowsTool(name string) bool {
	origName := name
	if _, apiPart, hasSep := plugin.SplitToolName(name); hasSep {
		origName = apiPart
	}
	if d.toolset == nil || d.isCoreToolName(name) || d.isCoreToolName(origName) {
		return true
	}
	if !d.matchesPatterns(name, origName, d.toolset.gatedToolPatterns) {
		return true
	}
	for skillName := range d.loaded {
		if d.matchesPatterns(name, origName, d.toolset.toolPatternsBySkill[skillName]) {
			return true
		}
	}
	return false
}

func (d Disclosure) matchesPatterns(wireName, origName string, patterns []string) bool {
	if matchesAllowedPattern(wireName, patterns) {
		return true
	}
	return origName != wireName && matchesAllowedPattern(origName, patterns)
}

// FilterResolver applies the same disclosure snapshot to lazy tool resolution.
func (d Disclosure) FilterResolver(resolver tools.Resolver) tools.Resolver {
	if resolver == nil || d.toolset == nil {
		return resolver
	}
	if dyn, ok := resolver.(tools.DynamicResolver); ok {
		return dynamicDisclosureResolver{
			disclosureResolver: disclosureResolver{disclosure: d, resolver: resolver},
			dynamic:            dyn,
		}
	}
	return disclosureResolver{disclosure: d, resolver: resolver}
}

// ToolAnchors returns inline tool anchors mapping each disclosed skill-gated tool
// to the first load_skill ToolResult call ID that unlocked it.
func (d Disclosure) ToolAnchors(allTools []tools.Tool) model.ToolAnchors {
	if d.toolset == nil || len(d.loadOrder) == 0 || len(allTools) == 0 {
		return model.ToolAnchors{}
	}
	seenTools := make(map[string]struct{})
	anchors := make([]model.ToolAnchor, 0, len(d.loadOrder))
	for _, load := range d.loadOrder {
		patterns := d.toolset.toolPatternsBySkill[load.skillName]
		if len(patterns) == 0 {
			continue
		}
		var names []string
		for _, tool := range allTools {
			if tool == nil {
				continue
			}
			name := tool.Spec().Name
			origName := plugin.OriginalToolName(tool)
			if name == "" || d.isCoreToolName(name) || d.isCoreToolName(origName) {
				continue
			}
			if _, claimed := seenTools[name]; claimed {
				continue
			}
			if d.matchesPatterns(name, origName, patterns) {
				seenTools[name] = struct{}{}
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			anchors = append(anchors, model.ToolAnchor{
				AfterToolCallID: load.toolCallID,
				ToolNames:       names,
			})
		}
	}
	return model.ToolAnchors{Anchors: anchors}
}

type disclosureResolver struct {
	disclosure Disclosure
	resolver   tools.Resolver
}

type dynamicDisclosureResolver struct {
	disclosureResolver
	dynamic tools.DynamicResolver
}

func (r dynamicDisclosureResolver) ListTurn(ctx context.Context) ([]tools.Tool, error) {
	resolved, err := r.dynamic.ListTurn(ctx)
	if err != nil {
		return nil, err
	}
	return r.disclosure.FilterTools(resolved), nil
}

func (r disclosureResolver) List(ctx context.Context) ([]tools.Tool, error) {
	resolved, err := r.resolver.List(ctx)
	if err != nil {
		return nil, err
	}
	return r.disclosure.FilterTools(resolved), nil
}

func (r disclosureResolver) Resolve(ctx context.Context, name string) (tools.Tool, error) {
	if !r.disclosure.AllowsTool(name) {
		return nil, nil
	}
	t, err := r.resolver.Resolve(ctx, name)
	if err != nil || t == nil {
		return t, err
	}
	// A hashed or aliased call can hide the original name from AllowsTool.
	if !r.disclosure.allowsToolInstance(t) {
		return nil, nil
	}
	return t, nil
}

func splitAllowedToolPatterns(value string) []string {
	return strings.FieldsFunc(value, func(char rune) bool {
		return char == ',' || unicode.IsSpace(char)
	})
}

func validateAllowedToolPatterns(skillName, value string) ([]string, error) {
	patterns := splitAllowedToolPatterns(value)
	for _, pattern := range patterns {
		if _, err := path.Match(pattern, "tool-name"); err != nil {
			return nil, fmt.Errorf("skills: invalid allowed-tools pattern %q in skill %q: %w", pattern, skillName, err)
		}
	}
	return patterns, nil
}

func matchesAllowedPattern(toolName string, patterns []string) bool {
	for _, pattern := range patterns {
		matched, err := path.Match(pattern, toolName)
		if err == nil && matched {
			return true
		}
	}
	return false
}

func uniqueSortedPatterns(patterns []string) []string {
	seen := make(map[string]struct{}, len(patterns))
	result := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		if _, exists := seen[pattern]; exists {
			continue
		}
		seen[pattern] = struct{}{}
		result = append(result, pattern)
	}
	sort.Strings(result)
	return result
}

func (d Disclosure) isCoreToolName(name string) bool {
	cfg := d.toolset.cfg
	return name == cfg.listToolName || name == cfg.loadToolName || name == cfg.loadResourceToolName
}
