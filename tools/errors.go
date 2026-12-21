package tools

import "errors"

// ErrLoopExit is returned by a tool to signal loop termination.
type ErrLoopExit struct {
	Escalate bool
}

func (e *ErrLoopExit) Error() string {
	if e.Escalate {
		return "tools: loop exit (escalate)"
	}
	return "tools: loop exit"
}

// ErrHandoff is returned by a tool to signal delegation to another agent.
type ErrHandoff struct {
	Agent string
}

func (e *ErrHandoff) Error() string {
	return "tools: handoff to " + e.Agent
}

// IsLoopExit checks if an error is a loop exit signal.
func IsLoopExit(err error) (*ErrLoopExit, bool) {
	var e *ErrLoopExit
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// IsHandoff checks if an error is a handoff signal.
func IsHandoff(err error) (*ErrHandoff, bool) {
	var e *ErrHandoff
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// ErrResolveFeedback may be returned by tools.Resolver.Resolve to surface an
// actionable model-facing message (e.g. instructions to activate a deferred tool)
// instead of the generic "tool not found" error.
type ErrResolveFeedback struct {
	Message string
}

func (e *ErrResolveFeedback) Error() string {
	return e.Message
}

// IsResolveFeedback checks if an error is an actionable resolver feedback signal.
func IsResolveFeedback(err error) (*ErrResolveFeedback, bool) {
	var e *ErrResolveFeedback
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}
