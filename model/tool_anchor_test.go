package model

import (
	"encoding/json"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveToolAnchorsSplitsBaselineAndInlineBatches(t *testing.T) {
	t.Parallel()

	allSpecs := []tools.ToolSpec{
		{Name: "search", Description: "Search"},
		{Name: "load_skill", Description: "Load skill"},
		{Name: "sql_query", Description: "Run SQL"},
		{Name: "chart_render", Description: "Render chart"},
	}

	msgs := []*Message{
		{Role: RoleUser, Parts: []content.Part{content.Text{Text: "analyze data"}}},
		{Role: RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "call_1", Name: "load_skill", Input: json.RawMessage(`{"name":"sql"}`)},
		}},
		{Role: RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "call_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "ok"}}},
		}},
		{Role: RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "call_2", Name: "load_skill", Input: json.RawMessage(`{"name":"chart"}`)},
		}},
		{Role: RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "call_2", Name: "load_skill", Parts: []content.Part{content.Text{Text: "ok"}}},
		}},
	}

	req := &Request{
		Tools:    allSpecs,
		Messages: msgs,
		Options: []Option{
			ToolAnchors{
				Anchors: []ToolAnchor{
					{AfterToolCallID: "call_1", ToolNames: []string{"sql_query", "missing_tool"}, Instructions: "SQL unlocked"},
					{AfterToolCallID: "call_2", ToolNames: []string{"sql_query", "chart_render"}}, // sql_query deduplicated (first anchor wins)
				},
			},
		},
	}

	baseline, byMsg, notice := ResolveToolAnchors(req)
	assert.Equal(t, DefaultIncrementalToolsNotice, notice)
	assert.Equal(t, []string{"search", "load_skill"}, specNames(baseline))
	require.Len(t, byMsg, 2)

	require.Len(t, byMsg[2], 1)
	assert.Equal(t, "call_1", byMsg[2][0].AfterToolCallID)
	assert.Equal(t, "SQL unlocked", byMsg[2][0].Instructions)
	assert.Equal(t, []string{"sql_query"}, specNames(byMsg[2][0].Tools))

	require.Len(t, byMsg[4], 1)
	assert.Equal(t, "call_2", byMsg[4][0].AfterToolCallID)
	assert.Equal(t, []string{"chart_render"}, specNames(byMsg[4][0].Tools))
}

func TestResolveToolAnchorsPerAnchorCompactionFallback(t *testing.T) {
	t.Parallel()

	allSpecs := []tools.ToolSpec{
		{Name: "search"},
		{Name: "sql_query"},
		{Name: "chart_render"},
	}

	// Simulate compaction having dropped call_1 (messages 1 & 2), leaving only call_2.
	compactedMsgs := []*Message{
		{Role: RoleUser, Parts: []content.Part{content.Text{Text: "summary"}}},
		{Role: RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "call_2", Name: "activate", Input: json.RawMessage(`{}`)},
		}},
		{Role: RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "call_2", Name: "activate", Parts: []content.Part{content.Text{Text: "ok"}}},
		}},
	}

	req := &Request{
		Tools:    allSpecs,
		Messages: compactedMsgs,
		Options: []Option{
			ToolAnchors{
				Notice: "Custom notice",
				Anchors: []ToolAnchor{
					{AfterToolCallID: "call_1", ToolNames: []string{"sql_query"}},
					{AfterToolCallID: "call_2", ToolNames: []string{"sql_query", "chart_render"}},
				},
			},
		},
	}

	baseline, byMsg, notice := ResolveToolAnchors(req)
	assert.Equal(t, "Custom notice", notice)
	// sql_query falls back to baseline instead of moving forward to call_2; chart_render stays anchored at call_2.
	assert.Equal(t, []string{"search", "sql_query"}, specNames(baseline))
	require.Len(t, byMsg, 1)
	require.Len(t, byMsg[2], 1)
	assert.Equal(t, []string{"chart_render"}, specNames(byMsg[2][0].Tools))
}

func TestResolveToolAnchorsFallbackEdgeCases(t *testing.T) {
	t.Parallel()

	specs := []tools.ToolSpec{{Name: "only_tool"}}

	t.Run("nil request", func(t *testing.T) {
		t.Parallel()
		b, m, n := ResolveToolAnchors(nil)
		assert.Nil(t, b)
		assert.Nil(t, m)
		assert.Empty(t, n)
	})

	t.Run("orphaned tool result without assistant tool use", func(t *testing.T) {
		t.Parallel()
		req := &Request{
			Tools: []tools.ToolSpec{{Name: "search"}, {Name: "sql_query"}},
			Messages: []*Message{
				{Role: RoleTool, Parts: []content.Part{
					content.ToolResult{ID: "call_orphan", Name: "load_skill"},
				}},
			},
			Options: []Option{
				ToolAnchors{Anchors: []ToolAnchor{{AfterToolCallID: "call_orphan", ToolNames: []string{"sql_query"}}}},
			},
		}
		b, m, n := ResolveToolAnchors(req)
		assert.Equal(t, []string{"search", "sql_query"}, specNames(b))
		assert.Nil(t, m)
		assert.Empty(t, n)
	})

	t.Run("anchoring all tools would leave baseline empty", func(t *testing.T) {
		t.Parallel()
		req := &Request{
			Tools: specs,
			Messages: []*Message{
				{Role: RoleAssistant, Parts: []content.Part{content.ToolUse{ID: "call_1", Name: "init"}}},
				{Role: RoleTool, Parts: []content.Part{content.ToolResult{ID: "call_1", Name: "init"}}},
			},
			Options: []Option{
				ToolAnchors{Anchors: []ToolAnchor{{AfterToolCallID: "call_1", ToolNames: []string{"only_tool"}}}},
			},
		}
		b, m, n := ResolveToolAnchors(req)
		assert.Equal(t, []string{"only_tool"}, specNames(b))
		assert.Nil(t, m)
		assert.Empty(t, n)
	})
}

func specNames(specs []tools.ToolSpec) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}
