package tools

import (
	"context"
	"encoding/json"
)

// Schedule controls how multiple tool calls within the same parallel tool wave
// are scheduled relative to one another. This metadata is framework-only and
// never serialized into the model-facing ToolSpec JSON schema.
type Schedule struct {
	// Ordered runs calls marked Ordered sequentially in emission order within
	// the same Scope. Unmarked calls in the same wave still run concurrently.
	Ordered bool
	// SerializeBy names a top-level JSON argument (for example "path") that
	// identifies the mutated resource. Calls within the same Scope whose
	// argument resolves to the same non-empty scalar value run sequentially in
	// emission order; calls targeting distinct resources run concurrently.
	SerializeBy string
	// Scope namespaces Ordered and SerializeBy coordination across related
	// tools (such as write_file and edit_file in one plugin). When empty on a
	// plugin-provided tool, the plugin runtime defaults Scope to Plugin.Name().
	Scope string
}

// ScheduledTool is an optional interface implemented by tools that declare
// wave-level concurrency constraints.
type ScheduledTool interface {
	Tool
	Schedule() Schedule
}

type scheduledTool struct {
	Tool
	schedule Schedule
}

func (t scheduledTool) Schedule() Schedule { return t.schedule }

// WithSchedule wraps t with wave-level scheduling metadata. Returns nil when t is nil.
func WithSchedule(t Tool, s Schedule) Tool {
	if t == nil {
		return nil
	}
	if inner, ok := t.(scheduledTool); ok {
		return scheduledTool{Tool: inner.Tool, schedule: s}
	}
	return scheduledTool{Tool: t, schedule: s}
}

// Ordered returns a Tool whose calls run sequentially in emission order within
// its Scope when multiple Ordered calls land in the same tool wave.
func Ordered(t Tool) Tool {
	if t == nil {
		return nil
	}
	var s Schedule
	if st, ok := t.(ScheduledTool); ok {
		s = st.Schedule()
	}
	s.Ordered = true
	return WithSchedule(t, s)
}

// SerializeBy returns a Tool whose calls sharing the same non-empty top-level
// JSON argument value (within the same Scope) run sequentially in emission order.
func SerializeBy(t Tool, arg string) Tool {
	if t == nil {
		return nil
	}
	var s Schedule
	if st, ok := t.(ScheduledTool); ok {
		s = st.Schedule()
	}
	s.SerializeBy = arg
	return WithSchedule(t, s)
}

// DefaultScheduleScope populates Schedule.Scope with defaultScope when t
// implements ScheduledTool with an active constraint and an empty Scope. Tools
// that do not implement ScheduledTool are returned unwrapped.
func DefaultScheduleScope(t Tool, defaultScope string) Tool {
	if t == nil || defaultScope == "" {
		return t
	}
	st, ok := t.(ScheduledTool)
	if !ok {
		return t
	}
	s := st.Schedule()
	if s.Scope != "" || (!s.Ordered && s.SerializeBy == "") {
		return t
	}
	s.Scope = defaultScope
	return WithSchedule(t, s)
}

// Handle delegates execution to the underlying Tool.
func (t scheduledTool) Handle(ctx context.Context, input json.RawMessage) (*Result, error) {
	return t.Tool.Handle(ctx, input)
}
