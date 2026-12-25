package tools

import (
	"context"
	"encoding/json"
)

// Schedule controls execution within one assistant tool wave. It is never
// included in the tool schema sent to the model.
type Schedule struct {
	// Ordered serializes ordered calls in this scope and takes precedence over SerializeBy.
	Ordered bool
	// SerializeBy groups calls by the scalar value of a top-level JSON input field.
	SerializeBy string
	// Scope defaults to the owning plugin's name or the empty string for root tools.
	Scope string
}

// ScheduledTool supplies execution constraints in addition to its tool spec.
type ScheduledTool interface {
	Tool
	Schedule() Schedule
}

type scheduledTool struct {
	Tool
	schedule Schedule
}

func (t scheduledTool) Schedule() Schedule { return t.schedule }

func (t scheduledTool) Handle(ctx context.Context, input json.RawMessage) (*Result, error) {
	return t.Tool.Handle(ctx, input)
}

func scheduleOf(t Tool) Schedule {
	if st, ok := t.(ScheduledTool); ok {
		return st.Schedule()
	}
	return Schedule{}
}

// WithSchedule replaces the tool's scheduling constraints.
func WithSchedule(t Tool, s Schedule) Tool {
	if t == nil {
		return nil
	}
	if inner, ok := t.(scheduledTool); ok {
		return scheduledTool{Tool: inner.Tool, schedule: s}
	}
	return scheduledTool{Tool: t, schedule: s}
}

// Ordered runs the tool in source order with other ordered calls in its scope.
func Ordered(t Tool) Tool {
	s := scheduleOf(t)
	s.Ordered = true
	return WithSchedule(t, s)
}

// SerializeBy serializes calls with the same resource value in the same scope.
// Missing, blank, null, and non-scalar values leave the call independent.
func SerializeBy(t Tool, arg string) Tool {
	s := scheduleOf(t)
	s.SerializeBy = arg
	return WithSchedule(t, s)
}

func DefaultScheduleScope(t Tool, defaultScope string) Tool {
	st, ok := t.(ScheduledTool)
	if !ok || defaultScope == "" {
		return t
	}
	s := st.Schedule()
	if s.Scope != "" || (!s.Ordered && s.SerializeBy == "") {
		return t
	}
	s.Scope = defaultScope
	return WithSchedule(t, s)
}
