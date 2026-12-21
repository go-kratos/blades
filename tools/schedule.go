package tools

import (
	"context"
	"encoding/json"
)

type Schedule struct {
	Ordered     bool
	SerializeBy string
	Scope       string
}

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

func WithSchedule(t Tool, s Schedule) Tool {
	if t == nil {
		return nil
	}
	if inner, ok := t.(scheduledTool); ok {
		return scheduledTool{Tool: inner.Tool, schedule: s}
	}
	return scheduledTool{Tool: t, schedule: s}
}

func Ordered(t Tool) Tool {
	s := scheduleOf(t)
	s.Ordered = true
	return WithSchedule(t, s)
}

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
