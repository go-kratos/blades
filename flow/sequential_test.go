package flow

import (
	"context"
	"errors"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/event"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultBridgeUsesLastTurn(t *testing.T) {
	t.Parallel()

	output := make(chan event.Output, 4)
	output <- event.TurnEnd{Parts: []content.Part{content.Text{Text: "intermediate"}}}
	output <- event.AssistantMessageEnd{Parts: []content.Part{content.Text{Text: "final"}}}
	output <- event.TurnEnd{Parts: []content.Part{content.Text{Text: "final"}}}
	output <- event.Done{}
	close(output)

	input, err := defaultBridge(output)
	require.NoError(t, err)
	next, ok := <-input
	if !ok {
		t.Fatal("defaultBridge closed without an input")
	}
	prompt, ok := next.(event.Prompt)
	if !ok {
		t.Fatalf("defaultBridge output = %T, want event.Prompt", next)
	}
	if got := content.TextFromParts(prompt.Parts); got != "final" {
		t.Fatalf("defaultBridge text = %q, want final", got)
	}
	if _, ok := <-input; ok {
		t.Fatal("defaultBridge emitted more than one input")
	}
}

func TestSequentialAgentPropagatesIntermediateError(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("intermediate agent failed")
	cases := []struct {
		name   string
		before []event.Output
	}{
		{name: "before a turn"},
		{
			name:   "after a turn with output",
			before: []event.Output{event.TurnEnd{Parts: []content.Part{content.Text{Text: "partial output"}}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := &scriptedOutputAgent{outputs: append(tc.before, event.Error{Err: wantErr}, event.Done{})}
			second := &recordingAgent{
				name: "second",
				respond: func(string) event.TurnEnd {
					return event.TurnEnd{Parts: []content.Part{content.Text{Text: "completed"}}}
				},
			}
			agent := NewSequentialAgent(SequentialConfig{SubAgents: []blades.Agent{first, second}})
			output, err := agent.Run(context.Background(), promptInput([]content.Part{content.Text{Text: "start"}}))
			require.NoError(t, err)
			items := collectOutputs(output)

			assert.Empty(t, second.Inputs())
			require.Len(t, items, 2)
			require.IsType(t, event.Error{}, items[0])
			assert.ErrorIs(t, items[0].(event.Error).Err, wantErr)
			assert.IsType(t, event.Done{}, items[1])
		})
	}
}

type scriptedOutputAgent struct{ outputs []event.Output }

func (*scriptedOutputAgent) Name() string        { return "scripted" }
func (*scriptedOutputAgent) Description() string { return "" }

func (a *scriptedOutputAgent) Run(context.Context, <-chan event.Input) (<-chan event.Output, error) {
	output := make(chan event.Output, len(a.outputs))
	for _, item := range a.outputs {
		output <- item
	}
	close(output)
	return output, nil
}
