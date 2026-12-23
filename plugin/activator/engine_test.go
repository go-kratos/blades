package activator_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/stretchr/testify/require"
)

func TestEngineCustomActivationAndReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine := activator.NewEngine([]plugin.Plugin{
		plugin.New("reports", plugin.WithInstruction("Write a summary.")),
		plugin.New("files", plugin.WithDisplayName("Local files"), plugin.WithTools(dummyTool{name: "read"})),
	}, activator.WithName("custom"), activator.WithToolName("load"))
	require.NoError(t, engine.Validate())
	catalog := engine.Catalog()
	require.Len(t, catalog, 2)
	catalog[0] = nil
	require.Equal(t, "reports", engine.Catalog()[0].Name())
	// A host can supply its own tool schema and argument parser.
	initial := engine.Restore(nil)
	targets := engine.TargetTools()
	require.Len(t, targets, 1)
	out, err := initial.Activate(ctx, []string{"reports", "Local files", "read", "missing"})
	require.NoError(t, err)
	require.Len(t, out.Activated, 2)
	require.Equal(t, []string{"missing"}, out.NotFound)
	require.Equal(t, "Write a summary.", out.Activated[0].Instructions)
	require.NotNil(t, out.Activated[0].Tools)
	require.Equal(t, []string{"read"}, out.Activated[1].Tools)
	require.Empty(t, initial.ActiveIDs())
	plan, err := initial.Plan(ctx, targets, nil)
	require.NoError(t, err)
	require.Empty(t, plan.Tools)
	_, err = plan.Resolver.Resolve(ctx, "read")
	require.ErrorContains(t, err, "call load")

	data, err := json.Marshal(out)
	require.NoError(t, err)
	parts := []content.Part{content.Text{Text: string(data)}}
	history := []*model.Message{{Role: model.RoleTool, Parts: []content.Part{
		content.ToolResult{ID: "other", Name: "activate_plugins", Parts: parts},
		content.ToolResult{ID: "failed", Name: "load", Parts: parts, IsError: true},
		content.ToolResult{ID: "ok", Name: "load", Parts: parts},
	}}}
	restored := engine.Restore(history)
	require.Equal(t, []string{"reports", "files"}, restored.ActiveIDs())
	plan, err = restored.Plan(ctx, targets, nil)
	require.NoError(t, err)
	require.Len(t, plan.Tools, 1)
	require.Len(t, plan.Anchors.Anchors, 1)
	require.Equal(t, "ok", plan.Anchors.Anchors[0].AfterToolCallID)
	again, err := restored.Activate(ctx, []string{"files", "REPORTS"})
	require.NoError(t, err)
	require.Equal(t, []string{"files", "reports"}, again.AlreadyActive)
	require.Empty(t, engine.Restore(nil).ActiveIDs())
}

func TestEngineCompilationAndValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	invalid := activator.NewEngine([]plugin.Plugin{plugin.New("empty")})
	require.Error(t, invalid.Validate())
	_, err := invalid.PlanTurn(ctx, plugin.TurnContext{})
	require.Error(t, err)
	_, err = invalid.Restore(nil).Activate(ctx, []string{"empty"})
	require.Error(t, err)

	engine := activator.NewEngine(activator.PluginsFromTools(dummyTool{name: "lookup"}), activator.WithName("custom"))
	compiled := engine.Compile(plugin.CompileContext{Features: model.NewFeatures(map[string]bool{plugin.FeatureToolNamespace: true}, plugin.ToolNamespaceFeatureSpec)})
	require.Equal(t, "custom____activate_plugins", compiled.WireToolName())
	require.Equal(t, "activate_plugins", engine.WireToolName())
	require.Equal(t, "lookup____lookup", compiled.TargetTools()[0].Spec().Name)
	_, err = engine.Merge(activator.NewEngine(nil, activator.WithName("different")))
	require.Error(t, err)
}
