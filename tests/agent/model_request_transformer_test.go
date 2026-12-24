package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/compact"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/event"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/session"
	"github.com/go-kratos/blades/tests/dummyprovider"
	"github.com/go-kratos/blades/tools"
	"github.com/stretchr/testify/require"
)

type modelCallObserver struct {
	hook.Noop
	request *model.Request
	err     error
}

func (o *modelCallObserver) AfterModel(_ context.Context, req *model.Request, _ *model.Response, err error) error {
	o.request, o.err = req, err
	return nil
}

func TestModelRequestTransformersRunAfterHooksInPluginOrder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		namespace bool
	}{
		{name: "namespace_off", namespace: false},
		{name: "namespace_on", namespace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			provider := newCaptureProvider(dummyprovider.TextResponse("ok"))
			observer := &modelCallObserver{}
			suffix := func(name string) plugin.Plugin {
				return plugin.New(name, plugin.WithModelRequestTransformerFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
					out := *req
					out.System += "/" + name
					return &out, nil
				}))
			}
			agent, err := blades.NewAgent("test",
				blades.WithModel(provider),
				blades.WithFeatures(map[string]bool{plugin.FeatureToolNamespace: tc.namespace}),
				blades.WithPlugins(suffix("first"), plugin.New("noop"), suffix("last")),
				blades.WithHooks(&mutateSystemHook{system: "before"}, observer),
			)
			require.NoError(t, err)
			_, err = collectAllAgentOutputs(t.Context(), agent, promptInputs("hello"))
			require.NoError(t, err)
			require.Len(t, provider.Requests(), 1)
			require.Equal(t, "before/first/last", provider.Requests()[0].System)
			require.NotNil(t, observer.request)
			require.Equal(t, "before", observer.request.System)
			require.NoError(t, observer.err)
		})
	}
}

func TestModelRequestTransformerOnlySeesFinalCompactedMessages(t *testing.T) {
	t.Parallel()

	provider := newCaptureProvider(dummyprovider.TextResponse("ok"))
	var seen []string
	transform := plugin.WithModelRequestTransformerFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
		seen = append(seen, content.TextFromParts(req.Messages[0].Parts))
		return req, nil
	})
	agent, err := blades.NewAgent("test",
		blades.WithModel(provider),
		blades.WithPlugins(plugin.New("media", transform)),
		blades.WithCompact(compact.CompactorFunc(func(context.Context, compact.Request) ([]*model.Message, error) {
			return []*model.Message{{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "summary"}}}}, nil
		})),
		blades.WithContextWindow(model.ContextWindow{MaxTokens: 14_000}),
		blades.WithTokenCounter(model.TokenCounterFunc(func(context.Context, *model.Request) (model.TokenCount, error) {
			return model.TokenCount{Input: 14_000}, nil
		})),
	)
	require.NoError(t, err)
	_, err = collectAllAgentOutputs(t.Context(), agent, promptInputs("long history"))
	require.NoError(t, err)
	require.Len(t, provider.Requests(), 1)
	require.Equal(t, []string{"summary"}, seen)
}

func TestModelRequestTransformerFailureSkipsProviderAndReportsToHooks(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("invalid image")
	for _, tc := range []struct {
		name    string
		failure error
		check   func(t *testing.T, err error)
	}{
		{
			name:    "explicit_error",
			failure: sentinel,
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorIs(t, err, sentinel)
			},
		},
		{
			name:    "nil_request",
			failure: nil,
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorContains(t, err, "nil model request")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			provider := dummyprovider.New(dummyprovider.TextResponse("unreachable"))
			observer := &modelCallObserver{}
			called := false
			agent, err := blades.NewAgent("test",
				blades.WithModel(provider),
				blades.WithHooks(observer),
				blades.WithPlugins(
					plugin.New("broken", plugin.WithModelRequestTransformerFunc(func(context.Context, *model.Request) (*model.Request, error) {
						return nil, tc.failure
					})),
					plugin.New("later", plugin.WithModelRequestTransformerFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
						called = true
						return req, nil
					})),
				),
			)
			require.NoError(t, err)
			outputs, err := collectAllAgentOutputs(t.Context(), agent, promptInputs("hello"))
			require.NoError(t, err)
			require.False(t, called)
			require.Zero(t, provider.CallCount())
			require.NotNil(t, observer.request)
			require.ErrorContains(t, observer.err, "broken")
			require.True(t, hasRuntimeError(outputs, observer.err))
			tc.check(t, observer.err)
		})
	}
}

type runnerMediaPlugin struct {
	plugin.Base
	isRunInstance bool
	protoCalls    *atomic.Int32
	runCounts     *[]int
	runIndex      int
}

func (p *runnerMediaPlugin) NewRun(context.Context) (plugin.Plugin, error) {
	idx := len(*p.runCounts)
	*p.runCounts = append(*p.runCounts, 0)
	return &runnerMediaPlugin{
		Base:          p.Base,
		isRunInstance: true,
		protoCalls:    p.protoCalls,
		runCounts:     p.runCounts,
		runIndex:      idx,
	}, nil
}

func (p *runnerMediaPlugin) Tools() []tools.Tool {
	return []tools.Tool{staticTextTool{name: "ack", result: "noted"}}
}

func (p *runnerMediaPlugin) TransformRequest(_ context.Context, req *model.Request) (*model.Request, error) {
	if !p.isRunInstance {
		p.protoCalls.Add(1)
		return nil, errors.New("prototype instance should not run TransformRequest")
	}
	(*p.runCounts)[p.runIndex]++

	changed := false
	msgs := slices.Clone(req.Messages)
	for i, msg := range msgs {
		if msg == nil {
			continue
		}
		var newParts []content.Part
		for j, part := range msg.Parts {
			fp, ok := part.(content.FilePart)
			if !ok {
				continue
			}
			if newParts == nil {
				newParts = slices.Clone(msg.Parts)
			}
			newParts[j] = content.DataPart{
				Bytes:    []byte("materialized:" + fp.URI),
				MIME:     fp.MIME,
				Filename: fp.Filename,
			}
		}
		if newParts != nil {
			clonedMsg := *msg
			clonedMsg.Parts = newParts
			msgs[i] = &clonedMsg
			changed = true
		}
	}
	if !changed {
		return req, nil
	}
	out := *req
	out.Messages = msgs
	return &out, nil
}

func TestModelRequestTransformerRunnerMaterializesMediaWithoutMutatingSession(t *testing.T) {
	t.Parallel()

	provider := newCaptureProvider(
		dummyprovider.ToolUseResponse("call_1", "media____ack", json.RawMessage(`{}`)),
		dummyprovider.TextResponse("inspected"),
		dummyprovider.TextResponse("second run"),
	)
	observer := &modelCallObserver{}
	var (
		protoCalls atomic.Int32
		runCounts  []int
	)
	mediaPlugin := &runnerMediaPlugin{
		Base:       plugin.NewBase("media"),
		protoCalls: &protoCalls,
		runCounts:  &runCounts,
	}
	agent, err := blades.NewAgent("test",
		blades.WithModel(provider),
		blades.WithFeatures(map[string]bool{plugin.FeatureToolNamespace: true}),
		blades.WithPlugins(mediaPlugin),
		blades.WithHooks(observer),
	)
	require.NoError(t, err)

	origFile := content.FilePart{URI: "s3://bucket/chart.png", MIME: "image/png", Filename: "chart.png"}
	sess := session.NewSession()
	ctx := session.NewContext(t.Context(), sess)
	in := make(chan event.Input, 1)
	in <- event.NewPrompt("inspect chart", origFile)
	close(in)

	_, err = collectAllAgentOutputs(ctx, agent, in)
	require.NoError(t, err)

	_, err = collectAllAgentOutputs(t.Context(), agent, promptInputs("plain text run"))
	require.NoError(t, err)

	require.Zero(t, protoCalls.Load())
	require.Equal(t, []int{2, 1}, runCounts)

	reqs := provider.Requests()
	require.Len(t, reqs, 3)
	wantInline := content.DataPart{
		Bytes:    []byte("materialized:s3://bucket/chart.png"),
		MIME:     "image/png",
		Filename: "chart.png",
	}
	require.Equal(t, wantInline, reqs[0].Messages[0].Parts[1])
	require.Equal(t, wantInline, reqs[1].Messages[0].Parts[1])

	history, err := sess.Messages(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, history)
	require.Equal(t, origFile, history[0].Parts[1])
}
