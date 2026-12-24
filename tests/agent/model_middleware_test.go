package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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

func TestModelMiddlewareRunsAfterBeforeModelHooksInChainOrder(t *testing.T) {
	t.Parallel()

	baseProvider := newCaptureProvider(dummyprovider.TextResponse("ok"))
	observer := &modelCallObserver{}
	suffix := func(name string) model.Middleware {
		return model.TransformRequestFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
			out := *req
			out.System += "/" + name
			return &out, nil
		})
	}
	provider := model.Chain(baseProvider, suffix("first"), suffix("last"))

	agent, err := blades.NewAgent("test",
		blades.WithModel(provider),
		blades.WithHooks(&mutateSystemHook{system: "before"}, observer),
	)
	require.NoError(t, err)
	_, err = collectAllAgentOutputs(t.Context(), agent, promptInputs("hello"))
	require.NoError(t, err)

	require.Len(t, baseProvider.Requests(), 1)
	require.Equal(t, "before/first/last", baseProvider.Requests()[0].System)
	require.NotNil(t, observer.request)
	require.Equal(t, "before", observer.request.System)
	require.NoError(t, observer.err)
}

func TestModelMiddlewareOnlySeesFinalCompactedMessagesAndCoversSummarizer(t *testing.T) {
	t.Parallel()

	mainBase := newCaptureProvider(dummyprovider.TextResponse("ok"))
	summaryBase := newCaptureProvider(dummyprovider.TextResponse("compacted summary"))

	var mainSeen []string
	mainProvider := model.Chain(mainBase, model.TransformRequestFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
		mainSeen = append(mainSeen, content.TextFromParts(req.Messages[0].Parts))
		return req, nil
	}))
	summaryProvider := model.Chain(summaryBase, model.TransformRequestFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
		out := *req
		out.System += "/summary-mw"
		return &out, nil
	}))

	compactor := compact.CompactorFunc(func(ctx context.Context, req compact.Request) ([]*model.Message, error) {
		text, err := compact.NewModelSummarizer(summaryProvider).Summarize(ctx, compact.SummaryRequest{Messages: req.Messages})
		if err != nil {
			return nil, err
		}
		return []*model.Message{{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: text}}}}, nil
	})

	agent, err := blades.NewAgent("test",
		blades.WithModel(mainProvider),
		blades.WithCompact(compactor),
		blades.WithContextWindow(model.ContextWindow{MaxTokens: 14_000}),
		blades.WithTokenCounter(model.TokenCounterFunc(func(context.Context, *model.Request) (model.TokenCount, error) {
			return model.TokenCount{Input: 14_000}, nil
		})),
	)
	require.NoError(t, err)

	_, err = collectAllAgentOutputs(t.Context(), agent, promptInputs("long history"))
	require.NoError(t, err)

	require.Len(t, summaryBase.Requests(), 1)
	require.Contains(t, summaryBase.Requests()[0].System, "/summary-mw")
	require.Len(t, mainBase.Requests(), 1)
	require.Equal(t, []string{"compacted summary"}, mainSeen)
}

func TestModelMiddlewareMaterializesMediaWithoutMutatingSession(t *testing.T) {
	t.Parallel()

	baseProvider := newCaptureProvider(
		dummyprovider.ToolUseResponse("call_1", "media____ack", json.RawMessage(`{}`)),
		dummyprovider.TextResponse("inspected"),
	)
	observer := &modelCallObserver{}

	materializeMedia := model.TransformRequestFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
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
	})

	ackPlugin := plugin.New("media", plugin.WithTools(staticTextTool{name: "ack", result: "noted"}))
	agent, err := blades.NewAgent("test",
		blades.WithModel(model.Chain(baseProvider, materializeMedia)),
		blades.WithFeatures(map[string]bool{plugin.FeatureToolNamespace: true}),
		blades.WithPlugins(ackPlugin),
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

	reqs := baseProvider.Requests()
	require.Len(t, reqs, 2)
	wantInline := content.DataPart{
		Bytes:    []byte("materialized:s3://bucket/chart.png"),
		MIME:     "image/png",
		Filename: "chart.png",
	}
	require.Equal(t, wantInline, reqs[0].Messages[0].Parts[1])
	require.Equal(t, wantInline, reqs[1].Messages[0].Parts[1])

	require.NotNil(t, observer.request)
	require.Equal(t, origFile, observer.request.Messages[0].Parts[1])

	history, err := sess.Messages(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, history)
	require.Equal(t, origFile, history[0].Parts[1])
}

func TestModelMiddlewareFailureSkipsProviderAndReportsToAfterModel(t *testing.T) {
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
				require.ErrorContains(t, err, "nil request")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			baseProvider := dummyprovider.New(dummyprovider.TextResponse("unreachable"))
			observer := &modelCallObserver{}
			called := false
			provider := model.Chain(
				baseProvider,
				model.TransformRequestFunc(func(context.Context, *model.Request) (*model.Request, error) {
					return nil, tc.failure
				}),
				model.TransformRequestFunc(func(_ context.Context, req *model.Request) (*model.Request, error) {
					called = true
					return req, nil
				}),
			)
			agent, err := blades.NewAgent("test",
				blades.WithModel(provider),
				blades.WithHooks(observer),
			)
			require.NoError(t, err)
			outputs, err := collectAllAgentOutputs(t.Context(), agent, promptInputs("hello"))
			require.NoError(t, err)
			require.False(t, called)
			require.Zero(t, baseProvider.CallCount())
			require.NotNil(t, observer.request)
			require.True(t, hasRuntimeError(outputs, observer.err))
			tc.check(t, observer.err)
		})
	}
}
