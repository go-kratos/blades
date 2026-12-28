package flow

import (
	"context"
	"errors"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/event"
	"github.com/stretchr/testify/require"
)

func TestRoutingAgentNoTarget(t *testing.T) {
	t.Parallel()

	agent, err := NewRoutingAgent(RoutingConfig{
		Name: "router",
		Router: RouterFunc(func(context.Context, event.Input, []blades.Agent) (blades.Agent, error) {
			return nil, nil
		}),
	})
	require.NoError(t, err)

	// No matching delegate should be a runtime error, not a nil method call.
	out, err := agent.Run(t.Context(), promptInput(content.NewParts("unrecognized input")))
	require.NoError(t, err)
	events := collectOutputs(out)
	require.Len(t, events, 2)
	failure, ok := events[0].(event.Error)
	require.True(t, ok)
	require.ErrorIs(t, failure.Err, ErrRouteTargetRequired)
	require.IsType(t, event.Done{}, events[1])

	_, err = blades.NewRunner(agent).Run(t.Context(), event.NewPrompt("unrecognized input"))
	require.ErrorIs(t, err, ErrRouteTargetRequired)
}

func TestRoutingAgentRouterError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("routing failed")
	agent, err := NewRoutingAgent(RoutingConfig{
		Name: "router",
		Router: RouterFunc(func(context.Context, event.Input, []blades.Agent) (blades.Agent, error) {
			return nil, wantErr
		}),
	})
	require.NoError(t, err)

	_, err = blades.NewRunner(agent).Run(t.Context(), event.NewPrompt("input"))
	require.ErrorIs(t, err, wantErr)
}

func TestRoutingAgentForwardsSelectedOutput(t *testing.T) {
	t.Parallel()

	target := &recordingAgent{
		name: "target",
		respond: func(input string) event.TurnEnd {
			return event.TurnEnd{Parts: content.NewParts(input + " -> target")}
		},
	}
	agent, err := NewRoutingAgent(RoutingConfig{
		Name:      "router",
		SubAgents: []blades.Agent{target},
		Router: RouterFunc(func(_ context.Context, _ event.Input, agents []blades.Agent) (blades.Agent, error) {
			return agents[0], nil
		}),
	})
	require.NoError(t, err)

	result, err := blades.NewRunner(agent).Run(t.Context(), event.NewPrompt("input"))
	require.NoError(t, err)
	require.Equal(t, "input -> target", result.Text())
	require.Equal(t, []string{"input"}, target.Inputs())
}
