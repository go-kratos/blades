package otel

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/go-kratos/blades/hook"
)

type turnTracer struct {
	noop.Tracer
	spans []*turnSpan
}

func (tr *turnTracer) Start(ctx context.Context, _ string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	span := &turnSpan{}
	tr.spans = append(tr.spans, span)
	return trace.ContextWithSpan(ctx, span), span
}

type turnSpan struct {
	noop.Span
	status codes.Code
	ends   int
}

func (s *turnSpan) SetStatus(code codes.Code, _ string) { s.status = code }
func (s *turnSpan) End(...trace.SpanEndOption)          { s.ends++ }

func TestTracingHookOverlappingTurns(t *testing.T) {
	t.Parallel()
	tracer := &turnTracer{}
	h := NewTracingHook()
	h.tracer = tracer

	// Two runs can both be on the first turn of the same agent.
	first := &hook.Turn{AgentName: "assistant", Turn: 1}
	second := &hook.Turn{AgentName: "assistant", Turn: 1}
	for _, turn := range []*hook.Turn{first, second} {
		if err := h.BeforeTurn(t.Context(), turn); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(tracer.spans); got != 2 {
		t.Fatalf("started %d spans, want 2", got)
	}

	if err := h.AfterTurn(t.Context(), first, nil, errors.New("first run failed")); err != nil {
		t.Fatal(err)
	}
	if err := h.AfterTurn(t.Context(), second, nil, nil); err != nil {
		t.Fatal(err)
	}

	for i, want := range []codes.Code{codes.Error, codes.Ok} {
		span := tracer.spans[i]
		if span.ends != 1 || span.status != want {
			t.Errorf("span %d ended %d times with status %s, want once with %s", i, span.ends, span.status, want)
		}
	}
}
