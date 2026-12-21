package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdkoption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tools"
	"github.com/google/jsonschema-go/jsonschema"
)

type claudeCapturedRequest struct {
	Body    []byte
	Headers http.Header
}

type claudeWireCapture struct {
	mu   sync.Mutex
	reqs []claudeCapturedRequest
}

func (c *claudeWireCapture) record(r *http.Request, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, claudeCapturedRequest{
		Body:    append([]byte(nil), body...),
		Headers: r.Header.Clone(),
	})
}

func (c *claudeWireCapture) at(t *testing.T, idx int) claudeCapturedRequest {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx < 0 || idx >= len(c.reqs) {
		t.Fatalf("request index %d out of range (len=%d)", idx, len(c.reqs))
	}
	return c.reqs[idx]
}

func newClaudeJSONServer(t *testing.T) (*httptest.Server, *claudeWireCapture) {
	t.Helper()
	cap := &claudeWireCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		cap.record(r, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_1",
			"type": "message",
			"role": "assistant",
			"model": "claude-test",
			"stop_reason": "end_turn",
			"content": [{"type": "text", "text": "ok"}],
			"usage": {"input_tokens": 10, "output_tokens": 2}
		}`))
	}))
	t.Cleanup(srv.Close)
	return srv, cap
}

func claudeSampleSpecs() []tools.ToolSpec {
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

func claudeTopLevelField(t *testing.T, raw []byte, field string) []byte {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal request JSON: %v", err)
	}
	return m[field]
}

func TestClaudeFeatureGatesOffLeavesWireUntouched(t *testing.T) {
	t.Parallel()

	srv, cap := newClaudeJSONServer(t)
	provider := NewModel(
		"claude-sonnet-4-6",
		WithBaseURL(srv.URL),
		WithAPIKey("test-key"),
	)

	req := &model.Request{
		System: "You are helpful.",
		Tools:  claudeSampleSpecs()[:3],
		Messages: []*model.Message{
			{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
			{Role: model.RoleAssistant, Parts: []content.Part{
				content.ToolUse{ID: "toolu_1", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
			}},
			{Role: model.RoleTool, Parts: []content.Part{
				content.ToolResult{ID: "toolu_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded"}}},
			}},
		},
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeMessage, TTL: time.Hour, Key: "sess-1"},
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "toolu_1", ToolNames: []string{"sql_query"}}}},
		},
	}

	if _, err := provider.Generate(context.Background(), req); err != nil {
		t.Fatalf("Generate returned error: %v", err)
	}

	got := cap.at(t, 0)
	if betas := got.Headers.Values("Anthropic-Beta"); len(betas) > 0 {
		t.Fatalf("unexpected anthropic-beta header when FeatureInlineTools is off: %v", betas)
	}
	if strings.Contains(string(got.Body), "cache_control") || strings.Contains(string(got.Body), "tool_addition") {
		t.Fatalf("unexpected cache_control or tool_addition when gates are off: %s", got.Body)
	}
	var parsed map[string]any
	if err := json.Unmarshal(got.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	wireTools, _ := parsed["tools"].([]any)
	if len(wireTools) != 3 {
		t.Fatalf("tools len = %d, want 3", len(wireTools))
	}
}

func TestClaudeInlineToolsAndPromptCacheBreakpoints(t *testing.T) {
	t.Parallel()

	srv, cap := newClaudeJSONServer(t)
	provider := NewModel(
		"claude-sonnet-4-6",
		WithBaseURL(srv.URL),
		WithAPIKey("test-key"),
		WithRequestOptions(sdkoption.WithHeader("anthropic-beta", "interleaved-thinking-2025-05-14")),
		WithFeatures(map[string]bool{
			model.FeaturePromptCache: true,
			model.FeatureInlineTools: true,
		}),
	)

	allSpecs := claudeSampleSpecs()

	// Step 1: initial turn before skill activation (baseline = [search, load_skill]).
	step1 := &model.Request{
		System: "You are helpful.",
		Tools:  allSpecs[:2],
		Messages: []*model.Message{
			{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
		},
	}
	if _, err := provider.Generate(context.Background(), step1); err != nil {
		t.Fatalf("Step 1 Generate error: %v", err)
	}

	// Step 2: load_skill returns toolu_1 unlocking sql_query (tool_addition sits at tail!).
	step2Msgs := []*model.Message{
		{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
		{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "toolu_1", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
		}},
		{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "toolu_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded analytics"}}},
		}},
	}
	step2 := &model.Request{
		System:   "You are helpful.",
		Tools:    allSpecs[:3],
		Messages: step2Msgs,
		Options: []model.Option{
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "toolu_1", ToolNames: []string{"sql_query"}}}},
		},
	}
	if _, err := provider.Generate(context.Background(), step2); err != nil {
		t.Fatalf("Step 2 Generate error: %v", err)
	}

	// Step 3: second incremental activation at toolu_2 unlocks chart_render.
	step3Msgs := append([]*model.Message{}, step2Msgs...)
	step3Msgs = append(step3Msgs,
		&model.Message{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "toolu_2", Name: "load_skill", Input: json.RawMessage(`{"name":"charts"}`)},
		}},
		&model.Message{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "toolu_2", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded charts"}}},
		}},
	)
	step3 := &model.Request{
		System:   "You are helpful.",
		Tools:    allSpecs,
		Messages: step3Msgs,
		Options: []model.Option{
			model.ToolAnchors{Anchors: []model.ToolAnchor{
				{AfterToolCallID: "toolu_1", ToolNames: []string{"sql_query"}},
				{AfterToolCallID: "toolu_2", ToolNames: []string{"chart_render"}},
			}},
		},
	}
	if _, err := provider.Generate(context.Background(), step3); err != nil {
		t.Fatalf("Step 3 Generate error: %v", err)
	}

	req1 := cap.at(t, 0)
	req2 := cap.at(t, 1)
	req3 := cap.at(t, 2)

	// 1. Top-level tools[] (including cache_control on baseline[last]) must stay byte-identical across all 3 steps!
	tools1 := claudeTopLevelField(t, req1.Body, "tools")
	tools2 := claudeTopLevelField(t, req2.Body, "tools")
	tools3 := claudeTopLevelField(t, req3.Body, "tools")
	if string(tools1) != string(tools2) || string(tools2) != string(tools3) {
		t.Fatalf("top-level tools[] mutated across steps!\n1=%s\n2=%s\n3=%s", tools1, tools2, tools3)
	}

	// 2. Beta headers: Step 2 merges inline-tools-2026-09-15 while preserving user-supplied beta header.
	betas := req2.Headers.Values("Anthropic-Beta")
	if !slices.Contains(betas, "interleaved-thinking-2025-05-14") || !slices.Contains(betas, inlineToolsBetaHeader) {
		t.Fatalf("expected merged anthropic-beta headers, got %v", betas)
	}

	// 3. Verify Step 2 messages & cache_control placement:
	//    messages = [0:user, 1:assistant(tool_use), 2:user(tool_result WITHOUT cache_control), 3:system(text, tool_addition WITH cache_control ttl=1h)]
	var step2Parsed struct {
		Tools    []map[string]any `json:"tools"`
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(req2.Body, &step2Parsed); err != nil {
		t.Fatal(err)
	}
	if len(step2Parsed.Tools) != 2 || step2Parsed.Tools[1]["cache_control"] == nil {
		t.Fatalf("baseline[last] missing cache_control: %#v", step2Parsed.Tools)
	}
	if len(step2Parsed.Messages) != 4 {
		t.Fatalf("step 2 messages len = %d, want 4", len(step2Parsed.Messages))
	}
	if step2Parsed.Messages[2].Content[0]["cache_control"] != nil {
		t.Fatalf("preceding tool_result block should NOT retain cache_control when tool_addition is at tail: %#v", step2Parsed.Messages[2])
	}
	tailSys := step2Parsed.Messages[3]
	if tailSys.Role != "system" || len(tailSys.Content) != 2 {
		t.Fatalf("unexpected tail system tool_addition message: %#v", tailSys)
	}
	if tailSys.Content[0]["type"] != "text" || tailSys.Content[0]["text"] != model.DefaultIncrementalToolsNotice {
		t.Fatalf("unexpected notice block: %#v", tailSys.Content[0])
	}
	if tailSys.Content[1]["type"] != "tool_addition" {
		t.Fatalf("unexpected tool_addition block: %#v", tailSys.Content[1])
	}
	cc, _ := tailSys.Content[1]["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" {
		t.Fatalf("tail tool_addition cache_control = %#v, want ephemeral", cc)
	}

	// 4. Verify Step 3 moves message cache_control off first tool_addition onto second tail tool_addition!
	var step3Parsed struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(req3.Body, &step3Parsed); err != nil {
		t.Fatal(err)
	}
	if len(step3Parsed.Messages) != 7 {
		t.Fatalf("step 3 messages len = %d, want 7", len(step3Parsed.Messages))
	}
	if step3Parsed.Messages[3].Content[1]["cache_control"] != nil {
		t.Fatalf("earlier tool_addition kept cache_control on step 3: %#v", step3Parsed.Messages[3])
	}
	if step3Parsed.Messages[6].Content[1]["cache_control"] == nil {
		t.Fatalf("new tail tool_addition missing cache_control on step 3: %#v", step3Parsed.Messages[6])
	}

	// 5. Step 4: simulate compaction dropping toolu_1 while toolu_2 survives.
	// sql_query must seamlessly fall back to top-level tools[] while chart_render stays inline at toolu_2.
	compacted := &model.Request{
		System:   "You are helpful.",
		Tools:    allSpecs,
		Messages: append([]*model.Message{step3Msgs[0]}, step3Msgs[3:]...),
		Options:  step3.Options,
	}
	if _, err := provider.Generate(context.Background(), compacted); err != nil {
		t.Fatalf("Step 4 Generate error: %v", err)
	}
	req4 := cap.at(t, 3)
	tools4 := string(claudeTopLevelField(t, req4.Body, "tools"))
	if !strings.Contains(tools4, `"sql_query"`) || strings.Contains(tools4, `"chart_render"`) {
		t.Fatalf("compacted sql_query should fall back to baseline while chart_render stays inline; tools=%s", tools4)
	}
}

func TestClaudeMalformedFeatureGateExpressionReturnsError(t *testing.T) {
	t.Parallel()

	provider := NewModel("claude-sonnet-4-6", WithFeatureGates("InlineTools"))
	_, err := provider.Generate(context.Background(), &model.Request{})
	if err == nil || !strings.Contains(err.Error(), "invalid feature gate") {
		t.Fatalf("expected invalid feature gate error, got %v", err)
	}
}

func TestClaudePromptCacheNormalizesBreakpointTTLOrdering(t *testing.T) {
	t.Parallel()

	srv, cap := newClaudeJSONServer(t)
	provider := NewModel(
		"claude-sonnet-4-6",
		WithBaseURL(srv.URL),
		WithAPIKey("test-key"),
		WithFeatures(map[string]bool{
			model.FeaturePromptCache: true,
			model.FeatureInlineTools: true,
		}),
	)

	allSpecs := claudeSampleSpecs()[:3]
	msgs := []*model.Message{
		{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
		{Role: model.RoleAssistant, Parts: []content.Part{
			content.ToolUse{ID: "toolu_1", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
		}},
		{Role: model.RoleTool, Parts: []content.Part{
			content.ToolResult{ID: "toolu_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded"}}},
		}},
	}

	// Case 1: 1h TTL on message scope (with tail inline tool_addition) promotes preceding system and tools breakpoints to 1h.
	reqMsg1h := &model.Request{
		System:   "You are helpful.",
		Tools:    allSpecs,
		Messages: msgs,
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeSystem, TTL: 5 * time.Minute},
			model.CacheHint{Scope: model.CacheScopeMessage, TTL: time.Hour},
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "toolu_1", ToolNames: []string{"sql_query"}}}},
		},
	}
	if _, err := provider.Generate(context.Background(), reqMsg1h); err != nil {
		t.Fatalf("Generate reqMsg1h error: %v", err)
	}

	var wire1 struct {
		System   []map[string]any `json:"system"`
		Tools    []map[string]any `json:"tools"`
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(cap.at(t, 0).Body, &wire1); err != nil {
		t.Fatal(err)
	}
	sysCC, _ := wire1.System[0]["cache_control"].(map[string]any)
	toolCC, _ := wire1.Tools[1]["cache_control"].(map[string]any)
	msgCC, _ := wire1.Messages[3].Content[1]["cache_control"].(map[string]any)
	if sysCC["ttl"] != "1h" || toolCC["ttl"] != "1h" || msgCC["ttl"] != "1h" {
		t.Fatalf("expected non-increasing promoted 1h TTLs across system/tools/message, got system=%v tools=%v message=%v", sysCC, toolCC, msgCC)
	}

	// Case 2: 1h TTL on system scope and 5m on message scope preserves 1h >= 5m >= 5m without over-promoting message.
	reqSys1h := &model.Request{
		System:   "You are helpful.",
		Tools:    allSpecs[:2],
		Messages: msgs[:1],
		Options: []model.Option{
			model.CacheHint{Scope: model.CacheScopeSystem, TTL: time.Hour},
			model.CacheHint{Scope: model.CacheScopeMessage, TTL: 5 * time.Minute},
		},
	}
	if _, err := provider.Generate(context.Background(), reqSys1h); err != nil {
		t.Fatalf("Generate reqSys1h error: %v", err)
	}
	var wire2 struct {
		System   []map[string]any `json:"system"`
		Tools    []map[string]any `json:"tools"`
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(cap.at(t, 1).Body, &wire2); err != nil {
		t.Fatal(err)
	}
	sysCC2, _ := wire2.System[0]["cache_control"].(map[string]any)
	toolCC2, _ := wire2.Tools[1]["cache_control"].(map[string]any)
	msgCC2, _ := wire2.Messages[0].Content[0]["cache_control"].(map[string]any)
	if sysCC2["ttl"] != "1h" || toolCC2["ttl"] != nil || msgCC2["ttl"] != "5m" {
		t.Fatalf("expected system=1h, tools=default(5m), message=5m; got system=%v tools=%v message=%v", sysCC2, toolCC2, msgCC2)
	}
}

func TestClaudeInlineToolsAbortsToFallbackWhenFollowedByUserMessage(t *testing.T) {
	t.Parallel()

	srv, cap := newClaudeJSONServer(t)
	provider := NewModel(
		"claude-sonnet-4-6",
		WithBaseURL(srv.URL),
		WithAPIKey("test-key"),
		WithFeatureGates("PromptCache=true,InlineTools=true"),
	)

	// Anchored RoleTool message is immediately followed by a RoleUser message (non-assistant),
	// which violates Anthropic inline-tools adjacency rules -> must abort to full req.Tools fallback!
	req := &model.Request{
		Tools: claudeSampleSpecs()[:3],
		Messages: []*model.Message{
			{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "analyze"}}},
			{Role: model.RoleAssistant, Parts: []content.Part{
				content.ToolUse{ID: "toolu_1", Name: "load_skill", Input: json.RawMessage(`{"name":"analytics"}`)},
			}},
			{Role: model.RoleTool, Parts: []content.Part{
				content.ToolResult{ID: "toolu_1", Name: "load_skill", Parts: []content.Part{content.Text{Text: "loaded"}}},
			}},
			{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "also check Q4"}}},
		},
		Options: []model.Option{
			model.ToolAnchors{Anchors: []model.ToolAnchor{{AfterToolCallID: "toolu_1", ToolNames: []string{"sql_query"}}}},
		},
	}

	if _, err := provider.Generate(context.Background(), req); err != nil {
		t.Fatalf("Generate error: %v", err)
	}

	got := cap.at(t, 0)
	if strings.Contains(string(got.Body), "tool_addition") {
		t.Fatalf("expected fallback without tool_addition when followed by user message: %s", got.Body)
	}
	if slices.Contains(got.Headers.Values("Anthropic-Beta"), inlineToolsBetaHeader) {
		t.Fatalf("expected inline-tools beta header to be omitted on fallback: %v", got.Headers)
	}
	var parsed map[string]any
	if err := json.Unmarshal(got.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	wireTools, _ := parsed["tools"].([]any)
	if len(wireTools) != 3 {
		t.Fatalf("fallback tools len = %d, want 3", len(wireTools))
	}
}
