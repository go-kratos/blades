package model

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/go-kratos/feature"
)

const (
	// FeaturePromptCache enables provider-side prompt caching
	// (e.g. Anthropic ephemeral cache_control breakpoints, OpenAI prompt_cache_key).
	FeaturePromptCache = "PromptCache"

	// FeatureInlineTools enables declaring anchored tools inline inside the
	// message stream instead of mutating top-level tools[], preserving cached prefixes.
	FeatureInlineTools = "InlineTools"

	// FeatureInlineToolsSearch enables declaring anchored tools via synthetic
	// client-executed tool_search_call / tool_search_output items (with defer_loading: true)
	// for Responses API endpoints that do not pass additional_tools through.
	FeatureInlineToolsSearch = "InlineToolsSearch"
)

// Features evaluates whether named provider feature gates are enabled.
type Features interface {
	Enabled(name string) bool
}

var _ Features = (*feature.Registry)(nil)

type disabledFeatures struct{}

func (disabledFeatures) Enabled(string) bool { return false }

// DisabledFeatures returns a default Features implementation with all gates disabled.
func DisabledFeatures() Features {
	return disabledFeatures{}
}

// FeatureSpec describes a feature gate that a provider registers on its own feature.Registry.
type FeatureSpec struct {
	Name        string
	Default     bool
	Stage       feature.Stage
	FromVersion string
	Description string
}

var (
	// PromptCacheFeatureSpec is the standard FeatureSpec for FeaturePromptCache.
	PromptCacheFeatureSpec = FeatureSpec{
		Name:        FeaturePromptCache,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Enable provider-side prompt caching",
	}

	// InlineToolsFeatureSpec is the standard FeatureSpec for FeatureInlineTools.
	InlineToolsFeatureSpec = FeatureSpec{
		Name:        FeatureInlineTools,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Declare anchored tools inline inside the message stream",
	}

	// InlineToolsSearchFeatureSpec is the standard FeatureSpec for FeatureInlineToolsSearch.
	InlineToolsSearchFeatureSpec = FeatureSpec{
		Name:        FeatureInlineToolsSearch,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Declare anchored tools inline via synthetic client tool_search items",
	}
)

// NewFeatures creates an isolated Features evaluator for specs with gates applied.
// When no gate overrides are supplied and all specs default to false, DisabledFeatures()
// is returned as the zero-allocation default implementation.
func NewFeatures(gates map[string]bool, specs ...FeatureSpec) Features {
	if len(gates) == 0 && allSpecsDisabledByDefault(specs) {
		return DisabledFeatures()
	}
	return NewFeatureRegistry(gates, specs...)
}

func allSpecsDisabledByDefault(specs []FeatureSpec) bool {
	for _, s := range specs {
		if s.Default {
			return false
		}
	}
	return true
}

// NewFeatureRegistry creates an isolated *feature.Registry populated with specs
// and applies gates for registered feature names (ignoring unknown names so a
// shared feature map can be passed across heterogeneous providers).
func NewFeatureRegistry(gates map[string]bool, specs ...FeatureSpec) *feature.Registry {
	reg := feature.NewRegistry()
	for _, spec := range specs {
		opts := []feature.Option{
			feature.WithFeatureStage(spec.Stage),
		}
		if spec.Description != "" {
			opts = append(opts, feature.WithFeatureDescription(spec.Description))
		}
		if spec.FromVersion != "" {
			opts = append(opts, feature.WithFeatureFromVersion(spec.FromVersion))
		}
		enabled := spec.Default
		if override, ok := gates[spec.Name]; ok {
			enabled = override
		}
		reg.MustRegister(spec.Name, enabled, opts...)
	}
	return reg
}

// ParseFeatureGates parses a comma-separated "Name=true,Other=false" expression
// into a boolean feature map suitable for provider With*Features options.
func ParseFeatureGates(expr string) (map[string]bool, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, nil
	}
	gates := make(map[string]bool)
	for _, token := range strings.Split(expr, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		rawName, rawVal, ok := strings.Cut(token, "=")
		name := strings.TrimSpace(rawName)
		if !ok || name == "" {
			return nil, fmt.Errorf("model: invalid feature gate %q: expected Name=true|false", token)
		}
		enabled, err := strconv.ParseBool(strings.TrimSpace(rawVal))
		if err != nil {
			return nil, fmt.Errorf("model: invalid feature gate value for %q: %w", name, err)
		}
		gates[name] = enabled
	}
	if len(gates) == 0 {
		return nil, nil
	}
	return gates, nil
}
