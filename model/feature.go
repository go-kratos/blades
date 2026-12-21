package model

import (
	"errors"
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

// EnsureFeatures returns reg (creating a new *feature.Registry when nil) with
// every spec registered if not already present.
func EnsureFeatures(reg *feature.Registry, specs ...FeatureSpec) *feature.Registry {
	if reg == nil {
		reg = feature.NewRegistry()
	}
	if len(specs) == 0 {
		return reg
	}
	known := registeredFeatureNames(reg)
	for _, spec := range specs {
		if _, exists := known[spec.Name]; exists {
			continue
		}
		MustRegisterFeature(reg, spec)
		known[spec.Name] = struct{}{}
	}
	return reg
}

// RegisterFeature registers a single FeatureSpec onto reg and returns its handle.
func RegisterFeature(reg *feature.Registry, spec FeatureSpec) (*feature.Feature, error) {
	if reg == nil {
		return nil, errors.New("model: feature registry is nil")
	}
	opts := []feature.Option{
		feature.WithFeatureStage(spec.Stage),
	}
	if spec.Description != "" {
		opts = append(opts, feature.WithFeatureDescription(spec.Description))
	}
	if spec.FromVersion != "" {
		opts = append(opts, feature.WithFeatureFromVersion(spec.FromVersion))
	}
	return reg.Register(spec.Name, spec.Default, opts...)
}

// MustRegisterFeature registers a FeatureSpec onto reg, panicking on duplicate registration.
func MustRegisterFeature(reg *feature.Registry, spec FeatureSpec) *feature.Feature {
	f, err := RegisterFeature(reg, spec)
	if err != nil {
		panic(err)
	}
	return f
}

// ApplyFeatures applies a structured gate map onto a provider-scoped *feature.Registry.
// Gate names not registered on reg are silently ignored so shared feature maps can be
// passed across heterogeneous providers.
func ApplyFeatures(reg *feature.Registry, gates map[string]bool) error {
	if reg == nil {
		return errors.New("model: feature registry is nil")
	}
	if len(gates) == 0 {
		return nil
	}
	known := registeredFeatureNames(reg)
	for name, enabled := range gates {
		if _, ok := known[name]; !ok {
			continue
		}
		if err := reg.SetEnabled(name, enabled); err != nil {
			return err
		}
	}
	return nil
}

// ApplyFeatureGates applies a comma-separated "Name=true,Other=false" expression
// safely to a provider-scoped *feature.Registry, ignoring unknown gates not
// registered on reg and returning a validation error on malformed pairs.
func ApplyFeatureGates(reg *feature.Registry, expr string) error {
	if reg == nil {
		return errors.New("model: feature registry is nil")
	}
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	known := registeredFeatureNames(reg)
	for _, token := range strings.Split(expr, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		rawName, rawVal, ok := strings.Cut(token, "=")
		name := strings.TrimSpace(rawName)
		if !ok || name == "" {
			return fmt.Errorf("model: invalid feature gate %q: expected Name=true|false", token)
		}
		enabled, err := strconv.ParseBool(strings.TrimSpace(rawVal))
		if err != nil {
			return fmt.Errorf("model: invalid feature gate value for %q: %w", name, err)
		}
		if _, exists := known[name]; !exists {
			continue
		}
		if err := reg.SetEnabled(name, enabled); err != nil {
			return err
		}
	}
	return nil
}

func registeredFeatureNames(reg *feature.Registry) map[string]struct{} {
	known := make(map[string]struct{})
	reg.Visit(func(f *feature.Feature) {
		known[f.Name()] = struct{}{}
	})
	return known
}
