package plugin_test

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/event"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tools"
)

type funcTool struct {
	name string
	desc string
	fn   func(ctx context.Context, input json.RawMessage) (*tools.Result, error)
}

func (t funcTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: t.name, Description: t.desc}
}

func (t funcTool) Handle(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	return t.fn(ctx, input)
}

type requestRecorder struct {
	hook.Noop
	mu   sync.Mutex
	reqs []*model.Request
}

func (r *requestRecorder) BeforeModel(_ context.Context, req *model.Request) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *req
	cp.Messages = append([]*model.Message(nil), req.Messages...)
	cp.Tools = append([]tools.ToolSpec(nil), req.Tools...)
	cp.Options = append([]model.Option(nil), req.Options...)
	r.reqs = append(r.reqs, &cp)
	return nil
}

func (r *requestRecorder) Requests() []*model.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*model.Request(nil), r.reqs...)
}

func runPrompt(ctx context.Context, agent blades.Agent, text string) ([]event.Output, error) {
	in := make(chan event.Input, 1)
	in <- event.NewPrompt(text)
	close(in)
	outCh, err := agent.Run(ctx, in)
	if err != nil {
		return nil, err
	}
	var out []event.Output
	for ev := range outCh {
		if errEv, ok := ev.(event.Error); ok {
			return out, errEv.Err
		}
		out = append(out, ev)
	}
	return out, nil
}

func findToolEndByID(outputs []event.Output, id string) (event.ToolEnd, bool) {
	for _, ev := range outputs {
		if te, ok := ev.(event.ToolEnd); ok && te.ID == id {
			return te, true
		}
	}
	return event.ToolEnd{}, false
}

func turnEndOutputs(outputs []event.Output) []event.TurnEnd {
	var turns []event.TurnEnd
	for _, ev := range outputs {
		if te, ok := ev.(event.TurnEnd); ok {
			turns = append(turns, te)
		}
	}
	return turns
}

func specNames(specs []tools.ToolSpec) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}

func joinTextParts(parts []content.Part) string {
	return content.TextFromParts(parts)
}
