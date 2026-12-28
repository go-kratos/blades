package flow

import "errors"

var (
	ErrRouterRequired = errors.New("flow: router is required for routing agent")

	// ErrRouteTargetRequired indicates that a router returned no target agent.
	ErrRouteTargetRequired = errors.New("flow: router returned no target agent")
)
