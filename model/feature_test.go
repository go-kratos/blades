package model

import (
	"flag"
	"testing"

	"github.com/go-kratos/feature"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFeatureImportDoesNotRegisterGlobalCommandLineFlag(t *testing.T) {
	t.Parallel()

	assert.Nil(t, flag.CommandLine.Lookup("feature-gates"))
}

func TestEnsureFeaturesCreatesAndIdempotentlyRegistersSpecs(t *testing.T) {
	t.Parallel()

	reg := EnsureFeatures(nil, PromptCacheFeatureSpec, InlineToolsFeatureSpec)
	require.NotNil(t, reg)
	assert.False(t, reg.Enabled(FeaturePromptCache))
	assert.False(t, reg.Enabled(FeatureInlineTools))

	require.NoError(t, reg.SetEnabled(FeatureInlineTools, true))
	same := EnsureFeatures(reg, PromptCacheFeatureSpec, InlineToolsFeatureSpec, InlineToolsSearchFeatureSpec)
	assert.Same(t, reg, same)
	assert.True(t, same.Enabled(FeatureInlineTools))
	assert.False(t, same.Enabled(FeatureInlineToolsSearch))
}

func TestFeatureRegistryIsolationAndParsing(t *testing.T) {
	t.Parallel()

	regA := feature.NewRegistry()
	cacheA := MustRegisterFeature(regA, FeatureSpec{
		Name:        FeaturePromptCache,
		Default:     false,
		Stage:       feature.StageAlpha,
		FromVersion: "0.7.0",
		Description: "Enable prompt caching",
	})
	inlineA := MustRegisterFeature(regA, FeatureSpec{
		Name:        FeatureInlineTools,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Enable inline tools",
	})

	regB := feature.NewRegistry()
	cacheB := MustRegisterFeature(regB, FeatureSpec{
		Name:    FeaturePromptCache,
		Default: false,
		Stage:   feature.StageAlpha,
	})

	assert.False(t, cacheA.Enabled())
	assert.Equal(t, "0.7.0", cacheA.FromVersion())
	assert.Empty(t, cacheA.ToVersion())
	assert.False(t, inlineA.Enabled())
	assert.False(t, cacheB.Enabled())

	// Empty expression and unknown gates should be handled safely without panicking.
	require.NoError(t, ApplyFeatureGates(regA, ""))
	require.NoError(t, ApplyFeatureGates(regA, "  "))
	require.NoError(t, ApplyFeatureGates(regA, "PromptCache=true, InlineToolsSearch=true"))
	assert.True(t, cacheA.Enabled())
	assert.False(t, inlineA.Enabled())
	assert.False(t, cacheB.Enabled(), "regB must remain isolated from regA")

	// ApplyFeatures map override ignores unknown gates and toggles known gates.
	require.NoError(t, ApplyFeatures(regA, map[string]bool{
		FeaturePromptCache:       false,
		FeatureInlineTools:       true,
		FeatureInlineToolsSearch: true,
	}))
	assert.False(t, cacheA.Enabled())
	assert.True(t, inlineA.Enabled())
}

func TestFeatureGatesValidationErrors(t *testing.T) {
	t.Parallel()

	reg := feature.NewRegistry()
	MustRegisterFeature(reg, FeatureSpec{Name: FeatureInlineTools})

	assert.Error(t, ApplyFeatureGates(nil, "InlineTools=true"))
	assert.Error(t, ApplyFeatures(nil, map[string]bool{FeatureInlineTools: true}))
	_, err := RegisterFeature(nil, FeatureSpec{Name: FeatureInlineTools})
	assert.Error(t, err)

	for _, invalid := range []string{
		"InlineTools",
		"=true",
		"InlineTools=",
		"InlineTools=notabool",
	} {
		assert.Error(t, ApplyFeatureGates(reg, invalid), "expected error for %q", invalid)
	}
}
