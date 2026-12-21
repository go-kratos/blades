package execute_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/internal/execute"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
)

type laneTestTool struct {
	name string
}

func (t laneTestTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: t.name}
}

func (t laneTestTool) Handle(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
	return tools.TextResult("ok"), nil
}

func TestPlanWaveLanes(t *testing.T) {
	t.Parallel()

	registry := map[string]tools.Tool{
		"read_file":  laneTestTool{name: "read_file"},
		"write_file": tools.DefaultScheduleScope(tools.SerializeBy(laneTestTool{name: "write_file"}, "path"), "fs"),
		"edit_file":  tools.DefaultScheduleScope(tools.SerializeBy(laneTestTool{name: "edit_file"}, "path"), "fs"),
		"db_write":   tools.DefaultScheduleScope(tools.SerializeBy(laneTestTool{name: "db_write"}, "path"), "db"),
		"post_msg":   tools.DefaultScheduleScope(tools.Ordered(laneTestTool{name: "post_msg"}), "chat"),
		"audit_log":  tools.DefaultScheduleScope(tools.Ordered(laneTestTool{name: "audit_log"}), "chat"),
		"other_ord":  tools.DefaultScheduleScope(tools.Ordered(laneTestTool{name: "other_ord"}), "other"),
	}

	calls := []content.ToolUse{
		{ID: "0", Name: "read_file", Input: json.RawMessage(`{"path":"/a.go"}`)},
		{ID: "1", Name: "write_file", Input: json.RawMessage(`{"path":"/a.go"}`)},
		{ID: "2", Name: "write_file", Input: json.RawMessage(`{"path":"/b.go"}`)},
		{ID: "3", Name: "edit_file", Input: json.RawMessage(`{"path":" /a.go "}`)}, // shares lane with call 1
		{ID: "4", Name: "db_write", Input: json.RawMessage(`{"path":"/a.go"}`)},    // distinct Scope ("db" != "fs")
		{ID: "5", Name: "post_msg", Input: json.RawMessage(`{"text":"first"}`)},
		{ID: "6", Name: "audit_log", Input: json.RawMessage(`{"text":"second"}`)}, // shares ordered "chat" lane with call 5
		{ID: "7", Name: "other_ord", Input: json.RawMessage(`{}`)},                // distinct ordered scope "other"
		{ID: "8", Name: "write_file", Input: json.RawMessage(`{"path":""}`)},      // empty resource -> own lane
		{ID: "9", Name: "write_file", Input: json.RawMessage(`not-json`)},         // malformed JSON -> own lane
	}

	lanes := execute.PlanWaveLanes(calls, func(name string) tools.Tool {
		return registry[name]
	})

	assert.Equal(t, [][]int{
		{0},
		{1, 3},
		{2},
		{4},
		{5, 6},
		{7},
		{8},
		{9},
	}, lanes)
}
