package blades

import (
	"testing"

	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/skills"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForkMergesSkillsPlugins(t *testing.T) {
	t.Parallel()

	first, err := skills.New(
		skills.Frontmatter{Name: "first-skill", Description: "The first skill."},
		"first instructions",
		skills.Resources{},
	)
	require.NoError(t, err)
	second, err := skills.New(
		skills.Frontmatter{Name: "second-skill", Description: "The second skill."},
		"second instructions",
		skills.Resources{},
	)
	require.NoError(t, err)

	base, err := NewAgent("base", WithModel(testProvider{name: "test"}), WithSkills(first))
	require.NoError(t, err)
	forked, err := Fork(base, WithPlugins(skills.NewPlugin([]skills.Skill{second})))
	require.NoError(t, err)

	fork := forked.(*llmAgent)
	require.Len(t, fork.plugins, 1)
	skillsPlugin, ok := fork.plugins[0].(*skills.Plugin)
	require.True(t, ok)
	require.NotNil(t, skillsPlugin.Toolset())
	assert.Contains(t, skillsPlugin.Toolset().Instruction(), "first-skill")
	assert.Contains(t, skillsPlugin.Toolset().Instruction(), "second-skill")
	assert.Len(t, skillsPlugin.Toolset().Tools(), 3)
}

func TestNewAgentRejectsInvalidSkillPlugin(t *testing.T) {
	t.Parallel()

	invalid := skills.Definition{
		Meta: skills.Frontmatter{Name: "INVALID", Description: "Invalid name."},
	}
	_, err := NewAgent("agent", WithModel(testProvider{name: "test"}), WithSkills(invalid))
	assert.ErrorContains(t, err, "lowercase kebab-case")
}

func TestNewAgentRejectsDuplicateNonMergeablePlugin(t *testing.T) {
	t.Parallel()

	_, err := NewAgent(
		"agent",
		WithModel(testProvider{name: "test"}),
		WithPlugins(plugin.New("custom"), plugin.New("custom")),
	)
	assert.ErrorContains(t, err, `duplicate plugin "custom"`)
}
