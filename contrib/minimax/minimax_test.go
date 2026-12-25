package minimax

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/model"
)

func TestEndpointsCoverBothRegions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		region    Region
		openAI    string
		anthropic string
		docs      string
	}{
		{RegionGlobal, "https://api.minimax.io/v1", "https://api.minimax.io/anthropic", "https://platform.minimax.io/docs"},
		{RegionChina, "https://api.minimaxi.com/v1", "https://api.minimaxi.com/anthropic", "https://platform.minimaxi.com/docs"},
	}
	for _, tc := range cases {
		ep, ok := Endpoints[tc.region]
		if !ok {
			t.Fatalf("region %q missing from Endpoints", tc.region)
		}
		if ep.OpenAIBaseURL != tc.openAI {
			t.Errorf("region %q OpenAIBaseURL = %q, want %q", tc.region, ep.OpenAIBaseURL, tc.openAI)
		}
		if ep.AnthropicBaseURL != tc.anthropic {
			t.Errorf("region %q AnthropicBaseURL = %q, want %q", tc.region, ep.AnthropicBaseURL, tc.anthropic)
		}
		if ep.DocsRoot != tc.docs {
			t.Errorf("region %q DocsRoot = %q, want %q", tc.region, ep.DocsRoot, tc.docs)
		}
	}
}

func TestModelMetadata(t *testing.T) {
	t.Parallel()

	m4 := Models[ModelM4]
	if ModelM4 != "MiniMax-M4" || m4.ContextWindow != 1000000 || len(m4.Thinking) != 1 || m4.Thinking[0] != ThinkingAdaptive {
		t.Fatalf("unexpected M4 model profile: %+v", m4)
	}

	m3, ok := Models[ModelM3]
	if !ok {
		t.Fatalf("model %q missing from Models", ModelM3)
	}
	if m3.ContextWindow != 1000000 {
		t.Errorf("M3 ContextWindow = %d, want 1000000", m3.ContextWindow)
	}
	if m3.Pricing.Input != 0.6 || m3.Pricing.Output != 2.4 || m3.Pricing.CacheRead != 0.12 {
		t.Errorf("M3 pricing = %+v, want input 0.6 output 2.4 cacheRead 0.12", m3.Pricing)
	}
	if m3.Pricing.CacheWrite != nil {
		t.Errorf("M3 CacheWrite = %v, want nil", *m3.Pricing.CacheWrite)
	}
	if got, want := len(m3.InputModalities), 3; got != want {
		t.Errorf("M3 InputModalities len = %d, want %d", got, want)
	}
	if !contains(m3.InputModalities, "image") || !contains(m3.InputModalities, "video") {
		t.Errorf("M3 InputModalities = %v, want image and video", m3.InputModalities)
	}
	if !contains(m3.Thinking, ThinkingAdaptive) || !contains(m3.Thinking, ThinkingDisabled) {
		t.Errorf("M3 Thinking = %v, want adaptive and disabled", m3.Thinking)
	}

	m27, ok := Models[ModelM27]
	if !ok {
		t.Fatalf("model %q missing from Models", ModelM27)
	}
	if m27.ContextWindow != 204800 {
		t.Errorf("M2.7 ContextWindow = %d, want 204800", m27.ContextWindow)
	}
	if m27.Pricing.Input != 0.3 || m27.Pricing.Output != 1.2 || m27.Pricing.CacheRead != 0.06 {
		t.Errorf("M2.7 pricing = %+v, want input 0.3 output 1.2 cacheRead 0.06", m27.Pricing)
	}
	if m27.Pricing.CacheWrite == nil || *m27.Pricing.CacheWrite != 0.375 {
		t.Errorf("M2.7 CacheWrite = %v, want 0.375", m27.Pricing.CacheWrite)
	}
	if got, want := len(m27.InputModalities), 1; got != want || m27.InputModalities[0] != "text" {
		t.Errorf("M2.7 InputModalities = %v, want [text]", m27.InputModalities)
	}
	if got, want := len(m27.Thinking), 1; got != want || m27.Thinking[0] != ThinkingAlwaysOn {
		t.Errorf("M2.7 Thinking = %v, want [always_on]", m27.Thinking)
	}
}

func TestBaseURLResolution(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		config    Config
		openAI    string
		anthropic string
	}{
		{"default region is global", Config{}, "https://api.minimax.io/v1", "https://api.minimax.io/anthropic"},
		{"explicit global", Config{Region: RegionGlobal}, "https://api.minimax.io/v1", "https://api.minimax.io/anthropic"},
		{"china", Config{Region: RegionChina}, "https://api.minimaxi.com/v1", "https://api.minimaxi.com/anthropic"},
		{"unknown region falls back to global", Config{Region: Region("mars")}, "https://api.minimax.io/v1", "https://api.minimax.io/anthropic"},
		{"explicit base url overrides", Config{Region: RegionChina, BaseURL: "https://proxy.example/v1"}, "https://proxy.example/v1", "https://proxy.example/v1"},
	}
	for _, tc := range cases {
		if got := tc.config.openAIBaseURL(); got != tc.openAI {
			t.Errorf("%s: openAIBaseURL = %q, want %q", tc.name, got, tc.openAI)
		}
		if got := tc.config.anthropicBaseURL(); got != tc.anthropic {
			t.Errorf("%s: anthropicBaseURL = %q, want %q", tc.name, got, tc.anthropic)
		}
	}
}

func TestNewModelReportsName(t *testing.T) {
	t.Parallel()
	if got := NewModel(ModelM3, Config{APIKey: "test"}).Name(); got != ModelM3 {
		t.Errorf("NewModel Name = %q, want %q", got, ModelM3)
	}
	if got := NewAnthropicModel(ModelM27, Config{Region: RegionChina, APIKey: "test"}).Name(); got != ModelM27 {
		t.Errorf("NewAnthropicModel Name = %q, want %q", got, ModelM27)
	}
}

func TestDefaultModelIsM3(t *testing.T) {
	t.Parallel()
	if DefaultModel != ModelM3 {
		t.Errorf("DefaultModel = %q, want %q", DefaultModel, ModelM3)
	}
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestM4Transports(t *testing.T) {
	const messagesStream = `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pong"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

`
	const messagesResponse = `{"type":"message","role":"assistant","content":[{"type":"thinking","thinking":"internal","signature":"test"},{"type":"text","text":"pong"}]}`
	const chatStream = `data: {"id":"chat","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"pong"}}]}

data: [DONE]

`
	for _, tc := range []struct {
		name, base, path, response, stream string
		newProvider                        func(string, Config) model.Provider
		configuredMax, wantMax             int64
	}{
		{"chat", "/v1", "/v1/chat/completions", `{"choices":[{"message":{"role":"assistant","content":"pong"}}]}`, chatStream, NewModel, 0, 0},
		{"messages", "/anthropic", "/anthropic/v1/messages", messagesResponse, messagesStream, NewAnthropicModel, 0, 4096},
		{"messages-explicit-budget", "/anthropic", "/anthropic/v1/messages", messagesResponse, messagesStream, NewAnthropicModel, 8192, 8192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Model     string `json:"model"`
					MaxTokens int64  `json:"max_tokens"`
					Stream    bool   `json:"stream"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != ModelM4 || request.MaxTokens != tc.wantMax || r.URL.Path != tc.path {
					t.Errorf("request path=%q model=%q max_tokens=%d decode=%v", r.URL.Path, request.Model, request.MaxTokens, err)
					http.Error(w, "invalid request", http.StatusBadRequest)
					return
				}
				if request.Stream {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, tc.stream)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.response)
			}))
			defer server.Close()
			provider := tc.newProvider(ModelM4, Config{BaseURL: server.URL + tc.base, APIKey: "fixture", MaxOutputTokens: tc.configuredMax})
			req := &model.Request{Messages: []*model.Message{{Role: model.RoleUser, Parts: []content.Part{content.Text{Text: "ping"}}}}}
			t.Run("generate", func(t *testing.T) {
				got, err := provider.Generate(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				if text := content.TextFromParts(got.Message.Parts); text != "pong" {
					t.Fatalf("answer = %q", text)
				}
			})
			t.Run("stream", func(t *testing.T) {
				got, err := model.Collect(provider.Stream(t.Context(), req))
				if err != nil {
					t.Fatal(err)
				}
				if text := content.TextFromParts(got.Message.Parts); text != "pong" {
					t.Fatalf("answer = %q", text)
				}
			})
		})
	}
}
