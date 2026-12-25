package plugin

import (
	"context"
	"slices"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/prompt"
)

type ContextInjector interface {
	InjectContext(ctx context.Context, messages []*model.Message) ([]*model.Message, error)
}

type ContextInjectorFunc func(ctx context.Context, messages []*model.Message) ([]*model.Message, error)

func (f ContextInjectorFunc) InjectContext(ctx context.Context, messages []*model.Message) ([]*model.Message, error) {
	if f == nil {
		return messages, nil
	}
	return f(ctx, messages)
}

type passthroughContextInjector struct{}

func (passthroughContextInjector) InjectContext(_ context.Context, messages []*model.Message) ([]*model.Message, error) {
	return messages, nil
}

type EveryUserMessageFunc func(ctx context.Context, msg *model.Message, index int, isLastUser bool) ([]content.Part, error)

type firstUserInjector struct {
	builder prompt.Builder
}

func (inj firstUserInjector) InjectContext(ctx context.Context, messages []*model.Message) ([]*model.Message, error) {
	text, err := buildPromptText(ctx, inj.builder)
	if err != nil || text == "" {
		return messages, err
	}
	idx := firstUserMessageIndex(messages)
	if idx < 0 {
		return messages, nil
	}
	cloned := slices.Clone(messages)
	updated := *messages[idx]
	updated.Parts = prependTextToParts(messages[idx].Parts, text)
	cloned[idx] = &updated
	return cloned, nil
}

func FirstUserPrompt(b prompt.Builder) ContextInjector {
	if b == nil {
		return passthroughContextInjector{}
	}
	return firstUserInjector{builder: b}
}

func FirstUserText(text string) ContextInjector {
	if text == "" {
		return passthroughContextInjector{}
	}
	return FirstUserPrompt(prompt.Text(text))
}

func EveryUserPrompt(fn EveryUserMessageFunc) ContextInjector {
	if fn == nil {
		return passthroughContextInjector{}
	}
	return ContextInjectorFunc(func(ctx context.Context, messages []*model.Message) ([]*model.Message, error) {
		lastUserIdx := lastUserMessageIndex(messages)
		if lastUserIdx < 0 {
			return messages, nil
		}
		var cloned []*model.Message
		for i, msg := range messages {
			if msg == nil || msg.Role != model.RoleUser {
				continue
			}
			parts, err := fn(ctx, msg, i, i == lastUserIdx)
			if err != nil {
				return nil, err
			}
			text, err := prompt.JoinText(parts)
			if err != nil {
				return nil, err
			}
			if text == "" {
				continue
			}
			if cloned == nil {
				cloned = slices.Clone(messages)
			}
			updated := *msg
			updated.Parts = appendTextToParts(msg.Parts, text)
			cloned[i] = &updated
		}
		if cloned == nil {
			return messages, nil
		}
		return cloned, nil
	})
}

func LastUserPrompt(b prompt.Builder) ContextInjector {
	if b == nil {
		return passthroughContextInjector{}
	}
	return ContextInjectorFunc(func(ctx context.Context, messages []*model.Message) ([]*model.Message, error) {
		text, err := buildPromptText(ctx, b)
		if err != nil || text == "" {
			return messages, err
		}
		idx := lastUserMessageIndex(messages)
		if idx < 0 {
			return messages, nil
		}
		cloned := slices.Clone(messages)
		updated := *messages[idx]
		updated.Parts = appendTextToParts(messages[idx].Parts, text)
		cloned[idx] = &updated
		return cloned, nil
	})
}

func LastUserText(text string) ContextInjector {
	if text == "" {
		return passthroughContextInjector{}
	}
	return LastUserPrompt(prompt.Text(text))
}

func TailUserPrompt(b prompt.Builder) ContextInjector {
	if b == nil {
		return passthroughContextInjector{}
	}
	return ContextInjectorFunc(func(ctx context.Context, messages []*model.Message) ([]*model.Message, error) {
		text, err := buildPromptText(ctx, b)
		if err != nil || text == "" {
			return messages, err
		}
		tailIdx := lastNonNilMessageIndex(messages)
		if tailIdx >= 0 && messages[tailIdx].Role == model.RoleUser {
			cloned := slices.Clone(messages)
			updated := *messages[tailIdx]
			updated.Parts = appendTextToParts(messages[tailIdx].Parts, text)
			cloned[tailIdx] = &updated
			return cloned, nil
		}
		cloned := make([]*model.Message, 0, len(messages)+1)
		cloned = append(cloned, messages...)
		cloned = append(cloned, &model.Message{
			Role:  model.RoleUser,
			Parts: []content.Part{content.Text{Text: text}},
		})
		return cloned, nil
	})
}

func TailUserText(text string) ContextInjector {
	if text == "" {
		return passthroughContextInjector{}
	}
	return TailUserPrompt(prompt.Text(text))
}

func ChainContextInjectors(injectors ...ContextInjector) ContextInjector {
	var normalized []ContextInjector
	var pendingFirst []prompt.Section

	flushFirst := func() {
		if len(pendingFirst) == 0 {
			return
		}
		normalized = append(normalized, firstUserInjector{builder: prompt.New(pendingFirst...)})
		pendingFirst = nil
	}

	for _, inj := range injectors {
		if inj == nil {
			continue
		}
		if _, isNoop := inj.(passthroughContextInjector); isNoop {
			continue
		}
		if first, isFirst := inj.(firstUserInjector); isFirst {
			pendingFirst = append(pendingFirst, first.builder.Build)
			continue
		}
		flushFirst()
		normalized = append(normalized, inj)
	}
	flushFirst()

	switch len(normalized) {
	case 0:
		return passthroughContextInjector{}
	case 1:
		return normalized[0]
	default:
		return chainedContextInjector{injectors: normalized}
	}
}

type chainedContextInjector struct {
	injectors []ContextInjector
}

func (c chainedContextInjector) InjectContext(ctx context.Context, messages []*model.Message) ([]*model.Message, error) {
	cur := messages
	for _, inj := range c.injectors {
		next, err := inj.InjectContext(ctx, cur)
		if err != nil {
			return nil, err
		}
		cur = next
	}
	return cur, nil
}

func CollectContextInjector(plugins []Plugin) ContextInjector {
	injectors := make([]ContextInjector, 0, len(plugins))
	for _, p := range plugins {
		if cp, ok := p.(ContextProvider); ok {
			injectors = append(injectors, cp.ContextInjector())
		}
	}
	return ChainContextInjectors(injectors...)
}

func InjectContext(ctx context.Context, plugins []Plugin, messages []*model.Message) ([]*model.Message, error) {
	return CollectContextInjector(plugins).InjectContext(ctx, messages)
}

func buildPromptText(ctx context.Context, b prompt.Builder) (string, error) {
	parts, err := b.Build(ctx)
	if err != nil || len(parts) == 0 {
		return "", err
	}
	return prompt.JoinText(parts)
}

func firstUserMessageIndex(messages []*model.Message) int {
	for i, msg := range messages {
		if msg != nil && msg.Role == model.RoleUser {
			return i
		}
	}
	return -1
}

func lastUserMessageIndex(messages []*model.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i] != nil && messages[i].Role == model.RoleUser {
			return i
		}
	}
	return -1
}

func lastNonNilMessageIndex(messages []*model.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i] != nil {
			return i
		}
	}
	return -1
}

func prependTextToParts(parts []content.Part, prefix string) []content.Part {
	if len(parts) > 0 {
		if first, ok := parts[0].(content.Text); ok {
			out := slices.Clone(parts)
			if first.Text == "" {
				out[0] = content.Text{Text: prefix}
				return out
			}
			out[0] = content.Text{Text: prefix + "\n\n" + first.Text}
			return out
		}
	}
	out := make([]content.Part, 0, 1+len(parts))
	out = append(out, content.Text{Text: prefix})
	out = append(out, parts...)
	return out
}

func appendTextToParts(parts []content.Part, suffix string) []content.Part {
	for i := len(parts) - 1; i >= 0; i-- {
		last, ok := parts[i].(content.Text)
		if !ok {
			continue
		}
		out := slices.Clone(parts)
		if last.Text == "" {
			out[i] = content.Text{Text: suffix}
			return out
		}
		out[i] = content.Text{Text: last.Text + "\n\n" + suffix}
		return out
	}
	out := make([]content.Part, 0, len(parts)+1)
	out = append(out, parts...)
	out = append(out, content.Text{Text: suffix})
	return out
}
