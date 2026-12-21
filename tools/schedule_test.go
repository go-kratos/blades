package tools_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubTool struct {
	name string
}

func (t stubTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: t.name}
}

func (t stubTool) Handle(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
	return tools.TextResult("ok"), nil
}

func TestScheduleDecorators(t *testing.T) {
	t.Parallel()

	assert.Nil(t, tools.WithSchedule(nil, tools.Schedule{Ordered: true}))
	assert.Nil(t, tools.Ordered(nil))
	assert.Nil(t, tools.SerializeBy(nil, "path"))

	base := stubTool{name: "write_file"}
	// Unscheduled tools stay unwrapped under DefaultScheduleScope.
	unwrapped := tools.DefaultScheduleScope(base, "fs")
	_, isScheduled := unwrapped.(tools.ScheduledTool)
	assert.False(t, isScheduled)

	serialized := tools.SerializeBy(base, "path")
	scoped := tools.DefaultScheduleScope(serialized, "fs")
	st, ok := scoped.(tools.ScheduledTool)
	require.True(t, ok)
	assert.Equal(t, tools.Schedule{SerializeBy: "path", Scope: "fs"}, st.Schedule())

	// Explicit scope is never overwritten by DefaultScheduleScope.
	explicit := tools.WithSchedule(base, tools.Schedule{Ordered: true, Scope: "custom"})
	kept := tools.DefaultScheduleScope(explicit, "fs")
	assert.Equal(t, "custom", kept.(tools.ScheduledTool).Schedule().Scope)

	// Chaining Ordered and SerializeBy preserves existing fields.
	both := tools.Ordered(scoped)
	assert.Equal(t, tools.Schedule{Ordered: true, SerializeBy: "path", Scope: "fs"}, both.(tools.ScheduledTool).Schedule())

	res, err := both.Handle(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, res.Parts, 1)
}
