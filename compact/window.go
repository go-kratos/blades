package compact

import (
	"context"

	"github.com/go-kratos/blades/model"
)

// WindowOption configures a window compactor.
type WindowOption func(*windowCompactor)

// WithMaxMessages sets the maximum number of messages for window compaction.
func WithMaxMessages(n int) WindowOption {
	return func(w *windowCompactor) {
		w.maxMessages = n
	}
}

// WithMaxTokens sets the maximum token budget for window compaction.
func WithMaxTokens(n int64) WindowOption {
	return func(w *windowCompactor) {
		w.maxTokens = n
	}
}

// NewWindow creates a sliding window compactor.
func NewWindow(opts ...WindowOption) Compactor {
	w := &windowCompactor{
		maxMessages: 100,
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

type windowCompactor struct {
	maxMessages int
	maxTokens   int64
}

func (w *windowCompactor) Compact(ctx context.Context, req Request) ([]*model.Message, error) {
	msgs := req.Messages
	if len(msgs) == 0 {
		return msgs, nil
	}
	groups, err := messageGroups(msgs)
	if err != nil {
		return nil, err
	}
	result := msgs
	if w.maxMessages > 0 && len(result) > w.maxMessages {
		start := retainLastMessages(groups, w.maxMessages)
		result = msgs[start:]
	}
	if w.maxTokens > 0 {
		// Each trim removes whole groups, so the original boundaries stay valid.
		// Skip the prefix already removed by the message limit.
		start := len(msgs) - len(result)
		for groups[0].start < start {
			groups = groups[1:]
		}
		for {
			tokens, err := countMessagesTokens(ctx, req.TokenCounter, result)
			if err != nil {
				return nil, err
			}
			if tokens <= w.maxTokens {
				break
			}
			if len(groups) <= 1 {
				break
			}
			groups = groups[1:]
			result = msgs[groups[0].start:]
		}
	}
	return result, nil
}
