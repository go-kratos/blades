package model

import (
	"context"
	"errors"
	"fmt"
	"iter"
)

// Middleware wraps a Provider with cross-cutting transport or payload behavior.
type Middleware func(Provider) Provider

// RequestTransformer prepares a Request before it is dispatched to a Provider.
// Treat the input Request and its Messages as read-only. Return the input
// unchanged or copy only the fields that need rewriting.
type RequestTransformer interface {
	TransformRequest(ctx context.Context, req *Request) (*Request, error)
}

// RequestTransformerFunc adapts a function into a RequestTransformer.
type RequestTransformerFunc func(ctx context.Context, req *Request) (*Request, error)

// TransformRequest implements RequestTransformer.
func (f RequestTransformerFunc) TransformRequest(ctx context.Context, req *Request) (*Request, error) {
	if f == nil {
		return req, nil
	}
	return f(ctx, req)
}

// Chain wraps p with middlewares so the first middleware is outermost and runs
// first on outgoing requests. Nil middlewares are ignored.
func Chain(p Provider, middlewares ...Middleware) Provider {
	if p == nil {
		return nil
	}
	wrapped := p
	for i := len(middlewares) - 1; i >= 0; i-- {
		mw := middlewares[i]
		if mw == nil {
			continue
		}
		next := mw(wrapped)
		if next != nil {
			wrapped = next
		}
	}
	return wrapped
}

// TransformRequest returns a Middleware that applies transformer before both
// Generate and Stream. Returning an error or a nil Request aborts the call
// before invoking the underlying Provider.
func TransformRequest(transformer RequestTransformer) Middleware {
	return func(next Provider) Provider {
		if next == nil || transformer == nil {
			return next
		}
		return &transformProvider{
			next:        next,
			transformer: transformer,
		}
	}
}

// TransformRequestFunc returns a Middleware that applies fn before both
// Generate and Stream.
func TransformRequestFunc(fn RequestTransformerFunc) Middleware {
	if fn == nil {
		return func(next Provider) Provider { return next }
	}
	return TransformRequest(fn)
}

type transformProvider struct {
	next        Provider
	transformer RequestTransformer
}

func (p *transformProvider) Name() string {
	return p.next.Name()
}

func (p *transformProvider) Generate(ctx context.Context, req *Request) (*Response, error) {
	nextReq, err := p.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	return p.next.Generate(ctx, nextReq)
}

func (p *transformProvider) Stream(ctx context.Context, req *Request) iter.Seq2[*Chunk, error] {
	return func(yield func(*Chunk, error) bool) {
		nextReq, err := p.prepare(ctx, req)
		if err != nil {
			yield(nil, err)
			return
		}
		for chunk, streamErr := range p.next.Stream(ctx, nextReq) {
			if !yield(chunk, streamErr) {
				return
			}
		}
	}
}

func (p *transformProvider) prepare(ctx context.Context, req *Request) (*Request, error) {
	if req == nil {
		return nil, errors.New("model: request is required")
	}
	nextReq, err := p.transformer.TransformRequest(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("model: transform request: %w", err)
	}
	if nextReq == nil {
		return nil, errors.New("model: transformer returned a nil request")
	}
	return nextReq, nil
}
