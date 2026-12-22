package example_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/event"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/go-kratos/blades/tests/dummyprovider"
	"github.com/go-kratos/blades/tests/testtools"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/require"
)

type calculatorSource struct {
	lists atomic.Int32
}

func (s *calculatorSource) List(ctx context.Context) ([]tools.Tool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A remote connector would discover its tools here.
	s.lists.Add(1)
	return []tools.Tool{testtools.NewCalculateTool()}, nil
}

func (*calculatorSource) Resolve(_ context.Context, name string) (tools.Tool, error) {
	if name == "calculate" {
		return testtools.NewCalculateTool(), nil
	}
	return nil, nil
}

type trace struct {
	hook.Noop
	source     *calculatorSource
	listCounts []int32
	visible    [][]string
	answer     string
}

func (tr *trace) BeforeModel(_ context.Context, req *model.Request) error {
	tr.listCounts = append(tr.listCounts, tr.source.lists.Load())
	var names []string
	for _, spec := range req.Tools {
		names = append(names, spec.Name)
	}
	tr.visible = append(tr.visible, names)
	return nil
}

func (tr *trace) AfterTool(_ context.Context, call *hook.ToolCall, result *tools.Result, err error) error {
	if call.ID == "calc" && err == nil && result != nil {
		tr.answer = content.TextFromParts(result.Parts)
	}
	return nil
}

func TestLazyActivation(t *testing.T) {
	t.Parallel()

	source := &calculatorSource{}
	tr := &trace{source: source}
	math := plugin.New("math",
		plugin.WithDescription("Evaluate arithmetic expressions."),
		plugin.WithInstruction("Show the expression and its result."),
		plugin.WithResolver(source),
	)
	provider := dummyprovider.New(
		dummyprovider.ToolUseResponse("activate", activator.DefaultToolName,
			json.RawMessage(`{"identifiers":["math"],"reason":"Evaluate 6 * 7"}`)),
		dummyprovider.ToolUseResponse("calc", "calculate", json.RawMessage(`{"expression":"6 * 7"}`)),
		dummyprovider.TextResponse("6 * 7 = 42"),
	)
	agent, err := blades.NewAgent("assistant",
		blades.WithModel(provider),
		blades.WithPlugins(activator.NewPlugin([]plugin.Plugin{math})),
		blades.WithHooks(tr),
	)
	require.NoError(t, err)

	_, err = blades.NewRunner(agent).Run(t.Context(), event.NewPrompt("What is 6 * 7?"))
	require.NoError(t, err)
	require.Len(t, tr.visible, 3)
	require.Equal(t, []string{activator.DefaultToolName}, tr.visible[0])
	require.Zero(t, tr.listCounts[0])
	require.Positive(t, tr.listCounts[1])
	require.Contains(t, tr.visible[1], "calculate")
	require.Equal(t, "6 * 7 = 42", tr.answer)
}
