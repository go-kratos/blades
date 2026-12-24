package model

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingProvider struct {
	name      string
	generated []*Request
	streamed  []*Request
	chunks    []*Chunk
}

func (p *recordingProvider) Name() string { return p.name }

func (p *recordingProvider) Generate(_ context.Context, req *Request) (*Response, error) {
	p.generated = append(p.generated, req)
	return &Response{
		Message:    &Message{Role: RoleAssistant, Parts: []content.Part{content.Text{Text: req.System}}},
		StopReason: StopEnd,
	}, nil
}

func (p *recordingProvider) Stream(_ context.Context, req *Request) iter.Seq2[*Chunk, error] {
	return func(yield func(*Chunk, error) bool) {
		p.streamed = append(p.streamed, req)
		if len(p.chunks) > 0 {
			for _, chunk := range p.chunks {
				if !yield(chunk, nil) {
					return
				}
			}
			return
		}
		yield(&Chunk{
			Parts:      []content.Part{content.Text{Text: req.System}},
			StopReason: StopEnd,
		}, nil)
	}
}

func TestChainAndTransformRequestOrder(t *testing.T) {
	t.Parallel()

	assert.Nil(t, Chain(nil, TransformRequestFunc(func(_ context.Context, req *Request) (*Request, error) {
		return req, nil
	})))

	base := &recordingProvider{
		name: "mock-model",
		chunks: []*Chunk{
			{Parts: []content.Part{content.Text{Text: "c1"}}},
			{Parts: []content.Part{content.Text{Text: "c2"}}, StopReason: StopEnd},
		},
	}
	appendSuffix := func(label string) Middleware {
		return TransformRequestFunc(func(_ context.Context, req *Request) (*Request, error) {
			out := *req
			out.System += "/" + label
			return &out, nil
		})
	}

	var nilFunc RequestTransformerFunc
	wrapped := Chain(
		base,
		nil,
		appendSuffix("first"),
		TransformRequest(nil),
		TransformRequestFunc(nil),
		TransformRequest(nilFunc),
		func(Provider) Provider { return nil },
		appendSuffix("second"),
	)

	assert.Equal(t, "mock-model", wrapped.Name())

	orig := &Request{System: "root"}
	resp, err := wrapped.Generate(t.Context(), orig)
	require.NoError(t, err)
	assert.Equal(t, "root", orig.System)
	require.Len(t, base.generated, 1)
	assert.Equal(t, "root/first/second", base.generated[0].System)
	assert.Equal(t, "root/first/second", content.TextFromParts(resp.Message.Parts))

	var seenChunks int
	for chunk, streamErr := range wrapped.Stream(t.Context(), orig) {
		require.NoError(t, streamErr)
		require.NotNil(t, chunk)
		seenChunks++
		break
	}
	assert.Equal(t, 1, seenChunks)
	require.Len(t, base.streamed, 1)
	assert.Equal(t, "root/first/second", base.streamed[0].System)
}

func TestTransformRequestErrorsSkipProvider(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("download failed")
	for _, tc := range []struct {
		name  string
		req   *Request
		fn    RequestTransformerFunc
		check func(t *testing.T, err error)
	}{
		{
			name: "nil_input_request",
			req:  nil,
			fn: func(_ context.Context, req *Request) (*Request, error) {
				return req, nil
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorContains(t, err, "request is required")
			},
		},
		{
			name: "explicit_error",
			req:  &Request{System: "base"},
			fn: func(context.Context, *Request) (*Request, error) {
				return nil, sentinel
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorIs(t, err, sentinel)
			},
		},
		{
			name: "nil_returned_request",
			req:  &Request{System: "base"},
			fn: func(context.Context, *Request) (*Request, error) {
				return nil, nil
			},
			check: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorContains(t, err, "nil request")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			base := &recordingProvider{name: "mock"}
			laterCalled := false
			wrapped := Chain(
				base,
				TransformRequestFunc(tc.fn),
				TransformRequestFunc(func(_ context.Context, req *Request) (*Request, error) {
					laterCalled = true
					return req, nil
				}),
			)

			_, genErr := wrapped.Generate(t.Context(), tc.req)
			tc.check(t, genErr)
			assert.False(t, laterCalled)
			assert.Empty(t, base.generated)

			var streamErr error
			for _, err := range wrapped.Stream(t.Context(), tc.req) {
				streamErr = err
			}
			tc.check(t, streamErr)
			assert.False(t, laterCalled)
			assert.Empty(t, base.streamed)
		})
	}
}
