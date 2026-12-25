package execute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubFeedbackResolver struct {
	err error
}

func (r stubFeedbackResolver) List(context.Context) ([]tools.Tool, error) {
	return nil, nil
}

func (r stubFeedbackResolver) Resolve(context.Context, string) (tools.Tool, error) {
	return nil, r.err
}

func TestExecuteSingleSurfacesResolveFeedback(t *testing.T) {
	t.Parallel()

	feedback := &tools.ErrResolveFeedback{
		Message: `Tool "sql_query" is not activated yet. Call activate_tools with ["sql_query"] first.`,
	}
	rt := NewRuntime(nil, stubFeedbackResolver{err: fmt.Errorf("wrapped: %w", feedback)}, nil)

	res := rt.Call(context.Background(), content.ToolUse{
		ID:    "call_1",
		Name:  "sql_query",
		Input: json.RawMessage(`{"q":"select 1"}`),
	})
	assert.True(t, res.IsError)
	assert.Equal(t, "call_1", res.ID)
	assert.Equal(t, "sql_query", res.Name)
	assert.Equal(t, feedback.Message, content.TextFromParts(res.Parts))
	got, ok := tools.IsResolveFeedback(res.Err)
	require.True(t, ok)
	assert.Equal(t, feedback.Message, got.Message)
}

func TestExecuteSingleFallsBackToGenericToolNotFoundOnOtherErrors(t *testing.T) {
	t.Parallel()

	for _, resolverErr := range []error{
		nil,
		errors.New("backend unavailable"),
		&tools.ErrResolveFeedback{Message: ""},
	} {
		rt := NewRuntime(nil, stubFeedbackResolver{err: resolverErr}, nil)
		res := rt.Call(context.Background(), content.ToolUse{
			ID:   "call_2",
			Name: "missing_tool",
		})
		assert.True(t, res.IsError)
		assert.Equal(t, "tool not found: missing_tool", content.TextFromParts(res.Parts))
	}
}

type countingErrorResolver struct {
	calls int
	err   error
}

func (r *countingErrorResolver) List(context.Context) ([]tools.Tool, error) {
	return nil, nil
}

func (r *countingErrorResolver) Resolve(context.Context, string) (tools.Tool, error) {
	r.calls++
	return nil, r.err
}

func TestRuntimeCachesNegativeResolveLookupsWithinWave(t *testing.T) {
	t.Parallel()

	feedback := &tools.ErrResolveFeedback{Message: "activate plugin first"}
	res := &countingErrorResolver{err: feedback}
	rt := NewRuntime(nil, res, nil)

	assert.Nil(t, rt.Tool(t.Context(), "unknown_tool"))
	assert.Nil(t, rt.Tool(t.Context(), "unknown_tool"))
	out := rt.Call(t.Context(), content.ToolUse{ID: "c1", Name: "unknown_tool"})
	assert.Nil(t, rt.Tool(t.Context(), "unknown_tool"))

	assert.Equal(t, 1, res.calls)
	assert.True(t, out.IsError)
	assert.Equal(t, "activate plugin first", content.TextFromParts(out.Parts))
}
