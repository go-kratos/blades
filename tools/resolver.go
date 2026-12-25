package tools

import "context"

// Resolver dynamically provides tools at runtime.
type Resolver interface {
	List(ctx context.Context) ([]Tool, error)
	Resolve(ctx context.Context, name string) (Tool, error)
}

// DynamicResolver is an optional extension of Resolver for tool sources whose
// visible tool set can change across turns within a single Agent.Run.
type DynamicResolver interface {
	Resolver
	ListTurn(ctx context.Context) ([]Tool, error)
}
