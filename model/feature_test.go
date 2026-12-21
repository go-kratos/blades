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

func TestDisabledAndNewFeaturesDefault(t *testing.T) {
	t.Parallel()

	def := NewFeatures(nil, PromptCacheFeatureSpec, InlineToolsFeatureSpec)
	assert.Equal(t, DisabledFeatures(), def)
	assert.False(t, def.Enabled(FeaturePromptCache))
	assert.False(t, def.Enabled(FeatureInlineTools))

	enabled := NewFeatures(map[string]bool{FeatureInlineTools: true}, PromptCacheFeatureSpec, InlineToolsFeatureSpec)
	assert.False(t, enabled.Enabled(FeaturePromptCache))
	assert.True(t, enabled.Enabled(FeatureInlineTools))
}

func TestNewFeatureRegistryIsolationAndMetadata(t *testing.T) {
	t.Parallel()

	gates, err := ParseFeatureGates("PromptCache=true, InlineToolsSearch=true")
	require.NoError(t, err)

	regA := NewFeatureRegistry(gates,
		FeatureSpec{
			Name:        FeaturePromptCache,
			Default:     false,
			Stage:       feature.StageAlpha,
			FromVersion: "0.7.0",
			Description: "Enable prompt caching",
		},
		InlineToolsFeatureSpec,
	)
	regB := NewFeatureRegistry(nil, PromptCacheFeatureSpec)

	assert.True(t, regA.Enabled(FeaturePromptCache))
	assert.False(t, regA.Enabled(FeatureInlineTools))
	assert.False(t, regA.Enabled(FeatureInlineToolsSearch), "unregistered gate must be ignored")
	assert.False(t, regB.Enabled(FeaturePromptCache), "regB must remain isolated from regA")

	var sawPromptCache bool
	regA.Visit(func(f *feature.Feature) {
		if f.Name() == FeaturePromptCache {
			sawPromptCache = true
			assert.Equal(t, "0.7.0", f.FromVersion())
			assert.Empty(t, f.ToVersion())
		}
	})
	assert.True(t, sawPromptCache)
}

func TestParseFeatureGates(t *testing.T) {
	t.Parallel()

	gates, err := ParseFeatureGates("")
	require.NoError(t, err)
	assert.Nil(t, gates)

	gates, err = ParseFeatureGates("   ")
	require.NoError(t, err)
	assert.Nil(t, gates)

	gates, err = ParseFeatureGates("PromptCache=true, InlineTools=false,")
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		FeaturePromptCache: true,
		FeatureInlineTools: false,
	}, gates)

	for _, invalid := range []string{
		"InlineTools",
		"=true",
		"InlineTools=",
		"InlineTools=notabool",
	} {
		_, err := ParseFeatureGates(invalid)
		assert.Error(t, err, "expected error for %q", invalid)
	}
}
