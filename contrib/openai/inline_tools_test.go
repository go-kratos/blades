package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tools"
	"github.com/go-kratos/feature"
	"github.com/google/jsonschema-go/jsonschema"
)

type wireCapture struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (c *wireCapture) record(b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := append([]byte(nil), b...)
	c.bodies = append(c.bodies, cp)
}

func (c *wireCapture) lastMap(t *testing.T) map[string]any {
	t.Helper()
	raw := c.atRaw(t, len(c.bodies)-1)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal wire body: %v\nraw=%s", err, raw)
	}
	return m
}

func (c *wireCapture) atRaw(t *testing.T, idx int) []byte {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx < 0 || idx >= len(c.bodies) {
		t.Fatalf("capture index %d out of range (len=%d)", idx, len(c.bodies))
	}
	return c.bodies[idx]
}

func newResponsesWireServer(t *testing.T) (*httptest.Server, *wireCapture) {
	t.Helper()
	cap := &wireCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		cap.record(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "resp_1",
			"object": "response",
			"status": "completed",
			"output": [{
				"type": "message",
				"id": "msg_1",
				"status": "completed",
				"role": "assistant",
				"content": [{"type": "output_text", "text": "ok", "annotations": []}]
			}],
			"usage": {"input_tokens": 10, "output_tokens": 2, "total_tokens": 12}
		}`))
	}))
	t.Cleanup(srv.Close)
	return srv, cap
}

func newChatWireServer(t *testing.T) (*httptest.Server, *wireCapture) {
	t.Helper()
	cap := &wireCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		cap.record(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl_1",
			"object": "chat.completion",
			"choices": [{
				"index": 0,
				"finish_reason": "stop",
				"message": {"role": "assistant", "content": "ok"}
			}],
			"usage": {"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12}
		}`))
	}))
	t.Cleanup(srv.Close)
	return srv, cap
}

func sampleInlineToolSpecs() []tools.ToolSpec {
	return []tools.ToolSpec{
		{
			Name:        "search",
			Description: "Search documents",
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"q": {Type: "string"},
				},
			},
		},
		{
			Name:        "load_skill",
			Description: "Load a skill",
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"name": {Type: "string"},
				},
			},
		},
		{
			Name:        "sql_query",
			Description: "Run SQL query",
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"sql": {Type: "string"},
				},
			},
		},
		{
			Name:        "chart_render",
			Description: "Render chart",
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"kind": {Type: "string"},
				},
			},
		},
	}
}

func rawJSONField(t *testing.T, raw []byte, field string) []byte {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal top-level JSON: %v", err)
	}
	return m[field]
}

func TestResponsesFeatureGatesOffLeavesWireUntouched(t *testing.T) {
	t.Parallel()

	srv, cap := newResponsesWireServer(t)
	provider := NewResponses(
		"gpt-test",
		WithResponsesBaseURL(srv.URL),
		WithResponsesAPIKey("test-key"),
	)

	specs := sampleInlineToolSpecs()[:3]
	req := &model.Request{
		Tools: specs,
		Messages: []*model.Message{
			{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
			{Role: model.RoleAssistant, Parts: []content.Part{
				content.ToolUse{ID: "call_1", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
			}},
			{Role: model.RoleTool, Parts: []content.Part{
				content.ToolResult{ID: "call_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded"}}},
			}},
		},
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeMessage, Key: "sess-123"},
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "call_1", ToolNames: []string{"sql_query"}}}},
		},
	}

	if _, err := provider.Generate(context.Background(), req); err != nil {
		t.Fatalf("Generate returned error: %v", err)
	}

	got := cap.lastMap(t)
	if _, hasCacheKey := got["prompt_cache_key"]; hasCacheKey {
		t.Fatalf("unexpected prompt_cache_key when FeaturePromptCache is off: %v", got["prompt_cache_key"])
	}
	wireTools, _ := got["tools"].([]any)
	if len(wireTools) != 3 {
		t.Fatalf("top-level tools count = %d, want 3 (full req.Tools)", len(wireTools))
	}
	wireInput, _ := got["input"].([]any)
	if len(wireInput) != 3 {
		t.Fatalf("input items len = %d, want 3 untouched items: %v", len(wireInput), wireInput)
	}
}

func TestResponsesInlineToolsPreservesPrefixAndFallsBackOnCompaction(t *testing.T) {
	t.Parallel()

	srv, cap := newResponsesWireServer(t)
	provider := NewResponses(
		"gpt-test",
		WithResponsesBaseURL(srv.URL),
		WithResponsesAPIKey("test-key"),
		WithResponsesFeatures(map[string]bool{
			model.FeaturePromptCache: true,
			model.FeatureInlineTools: true,
		}),
	)

	allSpecs := sampleInlineToolSpecs()

	// Step 1: initial request before any activation (only search + load_skill).
	step1 := &model.Request{
		Tools: allSpecs[:2],
		Messages: []*model.Message{
			{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
		},
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeMessage, Key: "sess-abc"},
		},
	}
	if _, err := provider.Generate(context.Background(), step1); err != nil {
		t.Fatalf("Step 1 Generate error: %v", err)
	}

	// Step 2: parallel tool batch (call_1 + call_other) unlocks sql_query, plus user steering on RoleTool.
	step2Msgs := []*model.Message{
		{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
		{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "call_1", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
			content.ToolUse{ID: "call_other", Name: "search", Input: json.RawMessage(`{"q":"metrics"}`)},
		}},
		{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "call_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded analytics"}}},
			content.ToolResult{ID: "call_other", Name: "search", Parts: []content.Part{content.Text{Text: "found metrics"}}},
			content.Text{Text: "Steering: focus on revenue"},
		}},
	}
	step2 := &model.Request{
		Tools:    allSpecs[:3],
		Messages: step2Msgs,
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeMessage, Key: "sess-abc"},
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "call_1", ToolNames: []string{"sql_query"}}}},
		},
	}
	if _, err := provider.Generate(context.Background(), step2); err != nil {
		t.Fatalf("Step 2 Generate error: %v", err)
	}

	// Step 3: second incremental activation unlocks chart_render at call_2.
	step3Msgs := append([]*model.Message{}, step2Msgs...)
	step3Msgs = append(step3Msgs,
		&model.Message{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "call_2", Name: "load_skill", Input: json.RawMessage(`{"name":"charts"}`)},
		}},
		&model.Message{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "call_2", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded charts"}}},
		}},
	)
	step3 := &model.Request{
		Tools:    allSpecs,
		Messages: step3Msgs,
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeMessage, Key: "sess-abc"},
			model.ToolAnchors{Anchors: []model.ToolAnchor{
				{AfterToolCallID: "call_1", ToolNames: []string{"sql_query"}},
				{AfterToolCallID: "call_2", ToolNames: []string{"chart_render"}},
			}},
		},
	}
	if _, err := provider.Generate(context.Background(), step3); err != nil {
		t.Fatalf("Step 3 Generate error: %v", err)
	}

	tools1 := rawJSONField(t, cap.atRaw(t, 0), "tools")
	tools2 := rawJSONField(t, cap.atRaw(t, 1), "tools")
	tools3 := rawJSONField(t, cap.atRaw(t, 2), "tools")
	if string(tools1) != string(tools2) || string(tools2) != string(tools3) {
		t.Fatalf("top-level tools[] mutated across steps!\nstep1=%s\nstep2=%s\nstep3=%s", tools1, tools2, tools3)
	}

	// Verify Step 2 wire structure: prompt_cache_key, contiguous function_call_output batch NOT split,
	// developer notice + additional_tools right after function_call_output batch, followed by user steering.
	var step2Map map[string]any
	if err := json.Unmarshal(cap.atRaw(t, 1), &step2Map); err != nil {
		t.Fatal(err)
	}
	if got := step2Map["prompt_cache_key"]; got != "sess-abc" {
		t.Fatalf("prompt_cache_key = %v, want sess-abc", got)
	}
	var step2Items []json.RawMessage
	if err := json.Unmarshal(rawJSONField(t, cap.atRaw(t, 1), "input"), &step2Items); err != nil {
		t.Fatal(err)
	}
	// Expected items in Step 2:
	// [0] user("analyze"), [1] function_call(call_1), [2] function_call(call_other),
	// [3] function_call_output(call_1), [4] function_call_output(call_other),
	// [5] developer(notice), [6] developer(additional_tools), [7] user("Steering: ...")
	if len(step2Items) != 8 {
		t.Fatalf("step 2 input len = %d, want 8\nraw=%s", len(step2Items), cap.atRaw(t, 1))
	}
	if !strings.Contains(string(step2Items[3]), `"function_call_output"`) || !strings.Contains(string(step2Items[4]), `"function_call_output"`) {
		t.Fatalf("parallel function_call_output batch was split: [3]=%s [4]=%s", step2Items[3], step2Items[4])
	}
	if !strings.Contains(string(step2Items[5]), `"role":"developer"`) || !strings.Contains(string(step2Items[5]), model.DefaultIncrementalToolsNotice) {
		t.Fatalf("item[5] missing developer notice: %s", step2Items[5])
	}
	if !strings.Contains(string(step2Items[6]), `"type":"additional_tools"`) || !strings.Contains(string(step2Items[6]), `"sql_query"`) {
		t.Fatalf("item[6] missing additional_tools sql_query: %s", step2Items[6])
	}

	// Verify Step 3 leaves the entire Step 2 input prefix (including the first anchor) byte-identical!
	var step3Items []json.RawMessage
	if err := json.Unmarshal(rawJSONField(t, cap.atRaw(t, 2), "input"), &step3Items); err != nil {
		t.Fatal(err)
	}
	for i := range step2Items {
		if string(step2Items[i]) != string(step3Items[i]) {
			t.Fatalf("step 3 mutated input prefix at index %d:\nstep2=%s\nstep3=%s", i, step2Items[i], step3Items[i])
		}
	}

	// Step 4: simulate compaction dropping call_1 while keeping call_2.
	compacted := &model.Request{
		Tools:    allSpecs,
		Messages: append([]*model.Message{step3Msgs[0]}, step3Msgs[3:]...),
		Options:  step3.Options,
	}
	if _, err := provider.Generate(context.Background(), compacted); err != nil {
		t.Fatalf("Step 4 Generate error: %v", err)
	}
	tools4 := string(rawJSONField(t, cap.atRaw(t, 3), "tools"))
	if !strings.Contains(tools4, `"sql_query"`) || strings.Contains(tools4, `"chart_render"`) {
		t.Fatalf("compacted sql_query should fall back to baseline while chart_render stays inline; tools=%s", tools4)
	}
}

func TestResponsesInlineToolsSearchEmitsSyntheticClientSearchPair(t *testing.T) {
	t.Parallel()

	srv, cap := newResponsesWireServer(t)
	reg := feature.NewRegistry()
	provider := NewResponses(
		"gpt-test",
		WithResponsesBaseURL(srv.URL),
		WithResponsesAPIKey("test-key"),
		WithResponsesFeatureRegistry(reg),
		WithResponsesFeatureGates("InlineTools=true,InlineToolsSearch=true"),
	)

	allSpecs := sampleInlineToolSpecs()[:3]
	req := &model.Request{
		Tools: allSpecs,
		Messages: []*model.Message{
			{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
			{Role: model.RoleAssistant, Parts: []content.Part{
				content.ToolUse{ID: "call:1/a", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
			}},
			{Role: model.RoleTool, Parts: []content.Part{
				content.ToolResult{ID: "call:1/a", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded"}}},
			}},
		},
		Options: []model.Option{
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "call:1/a", ToolNames: []string{"sql_query"}}}},
		},
	}

	if _, err := provider.Generate(context.Background(), req); err != nil {
		t.Fatalf("Generate error: %v", err)
	}

	got := cap.lastMap(t)
	wireTools, _ := got["tools"].([]any)
	if len(wireTools) != 2 {
		t.Fatalf("baseline tools len = %d, want 2", len(wireTools))
	}
	wireInput, _ := got["input"].([]any)
	if len(wireInput) != 5 {
		t.Fatalf("input len = %d, want 5: %v", len(wireInput), wireInput)
	}
	searchCall, _ := wireInput[3].(map[string]any)
	searchOut, _ := wireInput[4].(map[string]any)
	if searchCall["type"] != "tool_search_call" || searchCall["call_id"] != "blades_tool_load_call_1_a" || searchCall["execution"] != "client" {
		t.Fatalf("unexpected tool_search_call: %#v", searchCall)
	}
	args, _ := searchCall["arguments"].(map[string]any)
	if args["query"] != "sql_query" || args["limit"] != float64(1) {
		t.Fatalf("unexpected tool_search_call arguments: %#v", args)
	}
	if searchOut["type"] != "tool_search_output" || searchOut["call_id"] != "blades_tool_load_call_1_a" || searchOut["execution"] != "client" {
		t.Fatalf("unexpected tool_search_output: %#v", searchOut)
	}
	outTools, _ := searchOut["tools"].([]any)
	if len(outTools) != 1 {
		t.Fatalf("tool_search_output tools len = %d, want 1", len(outTools))
	}
	firstTool, _ := outTools[0].(map[string]any)
	if firstTool["name"] != "sql_query" || firstTool["defer_loading"] != true {
		t.Fatalf("unexpected deferred tool payload: %#v", firstTool)
	}
}

func TestChatInlineToolsAndPromptCacheWireFormat(t *testing.T) {
	t.Parallel()

	srv, cap := newChatWireServer(t)
	offProvider := NewChat("deepseek-chat", WithBaseURL(srv.URL), WithAPIKey("test-key"))
	onProvider := NewChat(
		"deepseek-chat",
		WithBaseURL(srv.URL),
		WithAPIKey("test-key"),
		WithChatFeatureGates("PromptCache=true,InlineTools=true"),
	)

	allSpecs := sampleInlineToolSpecs()
	step1Msgs := []*model.Message{
		{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
		{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "call_1", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
		}},
		{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "call_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded analytics"}}},
		}},
	}
	req1 := &model.Request{
		Tools:    allSpecs[:3],
		Messages: step1Msgs,
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeMessage, Key: "chat-sess-1"},
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "call_1", ToolNames: []string{"sql_query"}}}},
		},
	}

	// Gate off: full 3 tools, no <tools_added>, no prompt_cache_key.
	if _, err := offProvider.Generate(context.Background(), req1); err != nil {
		t.Fatalf("offProvider Generate error: %v", err)
	}
	if strings.Contains(string(cap.atRaw(t, 0)), "<tools_added>") || strings.Contains(string(cap.atRaw(t, 0)), "prompt_cache_key") {
		t.Fatalf("offProvider mutated payload: %s", cap.atRaw(t, 0))
	}

	// Gate on Step 1: 2 baseline tools + <tools_added> appended to call_1 tool message + prompt_cache_key.
	if _, err := onProvider.Generate(context.Background(), req1); err != nil {
		t.Fatalf("onProvider Step 1 Generate error: %v", err)
	}

	// Gate on Step 2: second activation at call_2 leaves baseline tools[] and call_1 message byte-identical.
	step2Msgs := append([]*model.Message{}, step1Msgs...)
	step2Msgs = append(step2Msgs,
		&model.Message{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "call_2", Name: "load_skill", Input: json.RawMessage(`{"name":"charts"}`)},
		}},
		&model.Message{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "call_2", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded charts"}}},
		}},
	)
	req2 := &model.Request{
		Tools:    allSpecs,
		Messages: step2Msgs,
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeMessage, Key: "chat-sess-1"},
			model.ToolAnchors{Anchors: []model.ToolAnchor{
				{AfterToolCallID: "call_1", ToolNames: []string{"sql_query"}},
				{AfterToolCallID: "call_2", ToolNames: []string{"chart_render"}},
			}},
		},
	}
	if _, err := onProvider.Generate(context.Background(), req2); err != nil {
		t.Fatalf("onProvider Step 2 Generate error: %v", err)
	}

	raw1 := cap.atRaw(t, 1)
	raw2 := cap.atRaw(t, 2)
	if string(rawJSONField(t, raw1, "tools")) != string(rawJSONField(t, raw2, "tools")) {
		t.Fatalf("chat top-level tools[] mutated across steps:\n1=%s\n2=%s", rawJSONField(t, raw1, "tools"), rawJSONField(t, raw2, "tools"))
	}
	var m1 map[string]any
	if err := json.Unmarshal(raw1, &m1); err != nil {
		t.Fatal(err)
	}
	if m1["prompt_cache_key"] != "chat-sess-1" {
		t.Fatalf("prompt_cache_key = %v, want chat-sess-1", m1["prompt_cache_key"])
	}
	var msgs1, msgs2 []json.RawMessage
	if err := json.Unmarshal(rawJSONField(t, raw1, "messages"), &msgs1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawJSONField(t, raw2, "messages"), &msgs2); err != nil {
		t.Fatal(err)
	}
	for i := range msgs1 {
		if string(msgs1[i]) != string(msgs2[i]) {
			t.Fatalf("chat message[%d] mutated on second activation:\n1=%s\n2=%s", i, msgs1[i], msgs2[i])
		}
	}
	var toolMsg map[string]any
	if err := json.Unmarshal(msgs1[2], &toolMsg); err != nil {
		t.Fatal(err)
	}
	contentStr, _ := toolMsg["content"].(string)
	for _, want := range []string{
		"loaded analytics\n<tools_added>\n",
		model.DefaultIncrementalToolsNotice,
		`{"name":"sql_query","description":"Run SQL query","parameters":{"properties":{"sql":{"type":"string"}},"type":"object"}}`,
		"\n</tools_added>",
	} {
		if !strings.Contains(contentStr, want) {
			t.Fatalf("tool message content missing %q:\n%s", want, contentStr)
		}
	}
}

func TestOpenAIMalformedFeatureGatesReturnError(t *testing.T) {
	t.Parallel()

	chat := NewChat("gpt-test", WithChatFeatureGates("InlineTools=bad"))
	if _, err := chat.Generate(context.Background(), &model.Request{}); err == nil || !strings.Contains(err.Error(), "invalid feature gate") {
		t.Fatalf("expected chat invalid feature gate error, got %v", err)
	}

	resp := NewResponses("gpt-test", WithResponsesFeatureGates("broken"))
	if _, err := resp.Generate(context.Background(), &model.Request{}); err == nil || !strings.Contains(err.Error(), "invalid feature gate") {
		t.Fatalf("expected responses invalid feature gate error, got %v", err)
	}
}
