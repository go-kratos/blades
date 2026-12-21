package anthropic

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"time"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	sdkoption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
	"github.com/go-kratos/blades/jsonrepair"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tools"
	"github.com/go-kratos/feature"
)

const inlineToolsBetaHeader = "inline-tools-2026-09-15"

type featureStep func(*feature.Registry) error

// Config holds configuration options for the Claude client.
type Config struct {
	BaseURL         string
	APIKey          string
	MaxOutputTokens int64
	Seed            int64
	TopK            int64
	TopP            float64
	Temperature     float64
	StopSequences   []string
	RequestOptions  []sdkoption.RequestOption
	ModelOptions    []model.Option
	Thinking        *anthropic.ThinkingConfigParamUnion
	// ToolInputJSONRepairer repairs malformed streamed tool input before it is
	// emitted. Nil disables repair.
	ToolInputJSONRepairer jsonrepair.Repairer
	// CacheControl enables prompt caching. When true, an ephemeral
	// cache_control breakpoint is added to the last content block of the last
	// message, as well as the final system block and the last tool, on every
	// request. Disabled by default.
	CacheControl bool
	// FeatureRegistry optionally supplies a pre-built feature registry for this provider.
	FeatureRegistry *feature.Registry
	// Features sets initial feature gate states by name (all gates default to false).
	Features map[string]bool
	// FeatureGates sets initial feature gate states from a "Name=true,Other=false" expression.
	FeatureGates string
	featureSteps []featureStep
}

// ModelOption configures a Claude model provider.
type ModelOption func(*Config)

// WithConfig applies a full Config value.
func WithConfig(config Config) ModelOption {
	return func(c *Config) {
		*c = config
	}
}

// WithBaseURL sets a custom API base URL.
func WithBaseURL(baseURL string) ModelOption {
	return func(c *Config) {
		c.BaseURL = baseURL
	}
}

// WithAPIKey sets the API key.
func WithAPIKey(apiKey string) ModelOption {
	return func(c *Config) {
		c.APIKey = apiKey
	}
}

// WithRequestOptions appends SDK request options.
func WithRequestOptions(opts ...sdkoption.RequestOption) ModelOption {
	return func(c *Config) {
		c.RequestOptions = append(c.RequestOptions, opts...)
	}
}

// WithParallelToolCalls configures whether the model may emit multiple tool calls in one response.
func WithParallelToolCalls(enabled bool) ModelOption {
	return func(c *Config) {
		c.ModelOptions = model.MergeOptions(c.ModelOptions, []model.Option{
			model.ParallelToolCalls{Enabled: enabled},
		})
	}
}

// WithToolInputJSONRepairer configures receive-side repair for malformed
// streamed tool input JSON. Nil disables repair.
func WithToolInputJSONRepairer(repairer jsonrepair.Repairer) ModelOption {
	return func(c *Config) {
		c.ToolInputJSONRepairer = repairer
	}
}

// WithFeatures overrides feature gates on this Claude provider instance.
// Supported gates: model.FeaturePromptCache, model.FeatureInlineTools.
func WithFeatures(gates map[string]bool) ModelOption {
	cloned := make(map[string]bool, len(gates))
	for k, v := range gates {
		cloned[k] = v
	}
	return func(c *Config) {
		c.featureSteps = append(c.featureSteps, func(reg *feature.Registry) error {
			return model.ApplyFeatures(reg, cloned)
		})
	}
}

// WithFeatureGates applies a comma-separated "Name=true,Other=false" feature
// gate expression to this Claude provider instance.
func WithFeatureGates(expr string) ModelOption {
	return func(c *Config) {
		c.featureSteps = append(c.featureSteps, func(reg *feature.Registry) error {
			return model.ApplyFeatureGates(reg, expr)
		})
	}
}

// WithFeatureRegistry binds a caller-managed *feature.Registry to this Claude provider.
func WithFeatureRegistry(reg *feature.Registry) ModelOption {
	return func(c *Config) {
		c.FeatureRegistry = reg
	}
}

func ensureFeature(reg *feature.Registry, spec model.FeatureSpec) *feature.Feature {
	var existing *feature.Feature
	reg.Visit(func(f *feature.Feature) {
		if f.Name() == spec.Name {
			existing = f
		}
	})
	if existing != nil {
		return existing
	}
	return model.MustRegisterFeature(reg, spec)
}

// NewModel creates a Claude provider from model options.
func NewModel(modelName string, opts ...ModelOption) model.Provider {
	config := Config{ToolInputJSONRepairer: jsonrepair.New()}
	for _, opt := range opts {
		opt(&config)
	}
	reg := config.FeatureRegistry
	if reg == nil {
		reg = feature.NewRegistry()
	}
	featPromptCache := ensureFeature(reg, model.FeatureSpec{
		Name:        model.FeaturePromptCache,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Enable ephemeral cache_control breakpoints on system, tools, and messages",
	})
	featInlineTools := ensureFeature(reg, model.FeatureSpec{
		Name:        model.FeatureInlineTools,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Declare anchored tools inline via inline-tools-2026-09-15 system tool_addition blocks",
	})
	var featureErr error
	if len(config.Features) > 0 {
		featureErr = model.ApplyFeatures(reg, config.Features)
	}
	if featureErr == nil && config.FeatureGates != "" {
		featureErr = model.ApplyFeatureGates(reg, config.FeatureGates)
	}
	for _, step := range config.featureSteps {
		if featureErr != nil {
			break
		}
		featureErr = step(reg)
	}
	sdkOpts := append([]sdkoption.RequestOption(nil), config.RequestOptions...)
	if config.BaseURL != "" {
		sdkOpts = append(sdkOpts, sdkoption.WithBaseURL(config.BaseURL))
	}
	if config.APIKey != "" {
		sdkOpts = append(sdkOpts, sdkoption.WithAPIKey(config.APIKey))
	}
	return &Claude{
		model:           modelName,
		config:          config,
		client:          anthropic.NewClient(sdkOpts...),
		features:        reg,
		featPromptCache: featPromptCache,
		featInlineTools: featInlineTools,
		featureErr:      featureErr,
	}
}

// Claude provides a unified interface for Claude API access.
type Claude struct {
	model           string
	config          Config
	client          anthropic.Client
	features        *feature.Registry
	featPromptCache *feature.Feature
	featInlineTools *feature.Feature
	featureErr      error
}

var _ model.Provider = (*Claude)(nil)

// Name returns the name of the Claude model.
func (m *Claude) Name() string {
	return m.model
}

// Generate generates content using the Claude API.
func (m *Claude) Generate(ctx context.Context, req *model.Request) (*model.Response, error) {
	params, callOpts, err := m.toClaudeRequest(req)
	if err != nil {
		return nil, fmt.Errorf("converting request: %w", err)
	}
	message, err := m.client.Messages.New(ctx, *params, callOpts...)
	if err != nil {
		return nil, fmt.Errorf("generating content: %w", err)
	}
	return convertClaudeToBlades(message)
}

// Stream executes the request and returns model chunks.
func (m *Claude) Stream(ctx context.Context, req *model.Request) iter.Seq2[*model.Chunk, error] {
	return func(yield func(*model.Chunk, error) bool) {
		params, callOpts, err := m.toClaudeRequest(req)
		if err != nil {
			yield(nil, err)
			return
		}
		streaming := m.client.Messages.NewStreaming(ctx, *params, callOpts...)
		defer streaming.Close()
		accumulator := newStreamAccumulator(m.config.ToolInputJSONRepairer)
		for streaming.Next() {
			event := streaming.Current()
			switch ev := event.AsAny().(type) {
			case anthropic.MessageStartEvent:
				accumulator.messageStart(ev)
			case anthropic.ContentBlockStartEvent:
				accumulator.startContentBlock(ev)
			case anthropic.ContentBlockDeltaEvent:
				if err := accumulator.deltaContentBlock(ev); err != nil {
					yield(nil, err)
					return
				}
				chunk := convertStreamDeltaToChunk(ev)
				if len(chunk.Parts) > 0 && !yield(chunk, nil) {
					return
				}
			case anthropic.ContentBlockStopEvent:
				if err := accumulator.stopContentBlock(ev); err != nil {
					yield(nil, err)
					return
				}
			case anthropic.MessageDeltaEvent:
				usage := accumulator.messageDelta(ev)
				chunk := &model.Chunk{
					StopReason: mapClaudeStopReason(ev.Delta.StopReason),
					Usage:      &usage,
				}
				if !yield(chunk, nil) {
					return
				}
			}
		}
		if err := streaming.Err(); err != nil {
			yield(nil, err)
			return
		}
		if err := accumulator.finishStream(); err != nil {
			yield(nil, err)
			return
		}
		toolParts := accumulator.toolParts()
		if len(toolParts) > 0 {
			yield(&model.Chunk{Parts: toolParts, StopReason: accumulator.stopReason}, nil)
		}
	}
}

func (m *Claude) promptCacheEnabled() bool {
	return m.config.CacheControl || (m.featPromptCache != nil && m.featPromptCache.Enabled())
}

func (m *Claude) inlineToolsEnabled() bool {
	return m.featInlineTools != nil && m.featInlineTools.Enabled()
}

// toClaudeParams converts Blades model requests and options to Claude MessageNewParams.
func (m *Claude) toClaudeParams(req *model.Request) (*anthropic.MessageNewParams, error) {
	params, _, err := m.toClaudeRequest(req)
	return params, err
}

func (m *Claude) toClaudeRequest(req *model.Request) (*anthropic.MessageNewParams, []sdkoption.RequestOption, error) {
	if m.featureErr != nil {
		return nil, nil, m.featureErr
	}
	params := &anthropic.MessageNewParams{
		Model: anthropic.Model(m.model),
	}
	if m.config.MaxOutputTokens > 0 {
		params.MaxTokens = m.config.MaxOutputTokens
	}
	if m.config.Temperature > 0 {
		params.Temperature = anthropic.Float(m.config.Temperature)
	}
	if m.config.TopK > 0 {
		params.TopK = anthropic.Int(m.config.TopK)
	}
	if m.config.TopP > 0 {
		params.TopP = anthropic.Float(m.config.TopP)
	}
	if len(m.config.StopSequences) > 0 {
		params.StopSequences = m.config.StopSequences
	}
	if m.config.Thinking != nil {
		params.Thinking = *m.config.Thinking
	}
	if req != nil && req.System != "" {
		params.System = []anthropic.TextBlockParam{{Text: req.System}}
	}

	mergedOpts := m.config.ModelOptions
	if req != nil {
		mergedOpts = model.MergeOptions(m.config.ModelOptions, req.Options)
	}
	cachingEnabled := m.promptCacheEnabled()
	var cacheBreakpoints claudeCacheBreakpoints
	if cachingEnabled {
		cacheBreakpoints = resolveClaudeCacheBreakpoints(mergedOpts)
	}

	var callOpts []sdkoption.RequestOption
	if req != nil {
		toolSpecs := req.Tools
		var (
			byMsgIndex map[int][]model.ResolvedToolAnchor
			notice     string
		)
		if m.inlineToolsEnabled() {
			anchorReq := *req
			anchorReq.Options = mergedOpts
			toolSpecs, byMsgIndex, notice = model.ResolveToolAnchors(&anchorReq)
			if len(byMsgIndex) > 0 && !canInsertClaudeInlineTools(req.Messages, byMsgIndex) {
				// Abort to full req.Tools fallback if any anchored tool_result message
				// is followed by a non-assistant message.
				toolSpecs = req.Tools
				byMsgIndex = nil
			}
		}
		if len(byMsgIndex) > 0 {
			callOpts = append(callOpts, sdkoption.WithHeaderAdd("anthropic-beta", inlineToolsBetaHeader))
		}

		lastMsgIdx := lastNonNilMessageIndex(req.Messages)
		for idx, msg := range req.Messages {
			if msg == nil {
				continue
			}
			switch msg.Role {
			case model.RoleUser:
				params.Messages = append(params.Messages, anthropic.NewUserMessage(convertPartsToContent(msg.Parts)...))
			case model.RoleAssistant:
				params.Messages = append(params.Messages, anthropic.NewAssistantMessage(convertPartsToContent(msg.Parts)...))
			case model.RoleTool:
				params.Messages = append(params.Messages, anthropic.NewUserMessage(convertPartsToContent(msg.Parts)...))
			}
			if anchors := byMsgIndex[idx]; len(anchors) > 0 {
				var tailCache *inlineEphemeralCacheControl
				if idx == lastMsgIdx && cachingEnabled {
					tailCache = &inlineEphemeralCacheControl{
						Type: "ephemeral",
						TTL:  string(cacheBreakpoints.message.TTL),
					}
				}
				inlineMsg, err := buildInlineToolAdditionMessage(anchors, notice, tailCache)
				if err != nil {
					return params, nil, fmt.Errorf("converting inline tools: %w", err)
				}
				params.Messages = append(params.Messages, inlineMsg)
			}
		}
		if len(toolSpecs) > 0 {
			claudeTools, err := convertBladesToolsToClaude(toolSpecs)
			if err != nil {
				return params, nil, fmt.Errorf("converting tools: %w", err)
			}
			params.Tools = claudeTools
		}
	}
	applyModelOptions(params, mergedOpts)
	if cachingEnabled {
		applyEphemeralCacheWithBreakpoints(params, cacheBreakpoints)
	}
	return params, callOpts, nil
}

func lastNonNilMessageIndex(messages []*model.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i] != nil {
			return i
		}
	}
	return -1
}

func canInsertClaudeInlineTools(messages []*model.Message, byMsgIndex map[int][]model.ResolvedToolAnchor) bool {
	for idx := range byMsgIndex {
		if idx < 0 || idx >= len(messages) || messages[idx] == nil || messages[idx].Role != model.RoleTool {
			return false
		}
		for next := idx + 1; next < len(messages); next++ {
			if messages[next] == nil {
				continue
			}
			if messages[next].Role != model.RoleAssistant {
				return false
			}
			break
		}
	}
	return true
}

type inlineSystemMessage struct {
	Role    string              `json:"role"`
	Content []inlineSystemBlock `json:"content"`
}

type inlineSystemBlock struct {
	Type         string                       `json:"type"`
	Text         string                       `json:"text,omitempty"`
	Tool         *inlineToolAdditionPayload   `json:"tool,omitempty"`
	CacheControl *inlineEphemeralCacheControl `json:"cache_control,omitempty"`
}

type inlineToolAdditionPayload struct {
	Type       string              `json:"type"`
	Definition anthropic.ToolParam `json:"definition"`
}

type inlineEphemeralCacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

func buildInlineToolAdditionMessage(
	anchors []model.ResolvedToolAnchor,
	notice string,
	tailCache *inlineEphemeralCacheControl,
) (anthropic.MessageParam, error) {
	var (
		specs        []tools.ToolSpec
		instructions []string
	)
	for _, a := range anchors {
		specs = append(specs, a.Tools...)
		if inst := strings.TrimSpace(a.Instructions); inst != "" {
			instructions = append(instructions, inst)
		}
	}
	toolParams, err := convertBladesToolsToClaudeParams(specs)
	if err != nil {
		return anthropic.MessageParam{}, err
	}

	var headerParts []string
	if notice != "" {
		headerParts = append(headerParts, notice)
	}
	headerParts = append(headerParts, instructions...)
	header := strings.Join(headerParts, "\n\n")

	blocks := make([]inlineSystemBlock, 0, len(toolParams)+1)
	if header != "" {
		blocks = append(blocks, inlineSystemBlock{
			Type: "text",
			Text: header,
		})
	}
	for _, tp := range toolParams {
		blocks = append(blocks, inlineSystemBlock{
			Type: "tool_addition",
			Tool: &inlineToolAdditionPayload{
				Type:       "tool_definition",
				Definition: tp,
			},
		})
	}
	if tailCache != nil && len(blocks) > 0 {
		blocks[len(blocks)-1].CacheControl = tailCache
	}
	return param.Override[anthropic.MessageParam](inlineSystemMessage{
		Role:    "system",
		Content: blocks,
	}), nil
}

func applyModelOptions(params *anthropic.MessageNewParams, opts []model.Option) {
	for _, opt := range opts {
		switch o := opt.(type) {
		case model.ParallelToolCalls:
			params.ToolChoice = anthropic.ToolChoiceUnionParam{
				OfAuto: &anthropic.ToolChoiceAutoParam{
					DisableParallelToolUse: anthropic.Bool(!o.Enabled),
				},
			}
		case model.Sampling:
			if o.Temperature != nil {
				params.Temperature = anthropic.Float(*o.Temperature)
			}
			if o.TopP != nil {
				params.TopP = anthropic.Float(*o.TopP)
			}
			if o.MaxTokens != nil {
				params.MaxTokens = int64(*o.MaxTokens)
			}
			if len(o.Stop) > 0 {
				params.StopSequences = o.Stop
			}
		}
	}
}

// applyEphemeralCache stamps an ephemeral cache_control breakpoint on the last
// block of each cacheable section: system, tools, and messages.
func applyEphemeralCache(params *anthropic.MessageNewParams) {
	applyEphemeralCacheWithBreakpoints(params, resolveClaudeCacheBreakpoints(nil))
}

type claudeCacheBreakpoints struct {
	system  anthropic.CacheControlEphemeralParam
	tools   anthropic.CacheControlEphemeralParam
	message anthropic.CacheControlEphemeralParam
}

func applyEphemeralCacheWithBreakpoints(params *anthropic.MessageNewParams, bp claudeCacheBreakpoints) {
	if len(params.System) > 0 {
		params.System[len(params.System)-1].CacheControl = bp.system
	}
	if len(params.Tools) > 0 {
		if cc := params.Tools[len(params.Tools)-1].GetCacheControl(); cc != nil {
			*cc = bp.tools
		}
	}
	if len(params.Messages) > 0 {
		last := &params.Messages[len(params.Messages)-1]
		if len(last.Content) > 0 {
			if cc := last.Content[len(last.Content)-1].GetCacheControl(); cc != nil {
				*cc = bp.message
			}
		}
	}
}

// resolveClaudeCacheBreakpoints computes the ephemeral cache_control parameters
// for system, tools, and messages while enforcing Anthropic's monotonically
// non-increasing TTL invariant (system >= tools >= message, where 1h > 5m).
func resolveClaudeCacheBreakpoints(opts []model.Option) claudeCacheBreakpoints {
	bp := claudeCacheBreakpoints{
		system:  rawCacheControlForScope(opts, model.CacheScopeSystem),
		tools:   rawCacheControlForScope(opts, model.CacheScopeTool),
		message: rawCacheControlForScope(opts, model.CacheScopeMessage),
	}
	if bp.message.TTL == anthropic.CacheControlEphemeralTTLTTL1h {
		bp.tools.TTL = anthropic.CacheControlEphemeralTTLTTL1h
	}
	if bp.tools.TTL == anthropic.CacheControlEphemeralTTLTTL1h {
		bp.system.TTL = anthropic.CacheControlEphemeralTTLTTL1h
	}
	return bp
}

func rawCacheControlForScope(opts []model.Option, scope model.CacheScope) anthropic.CacheControlEphemeralParam {
	cc := anthropic.NewCacheControlEphemeralParam()
	var fallback *model.CacheHint
	for i := range opts {
		ch, ok := opts[i].(model.CacheHint)
		if !ok || ch.TTL <= 0 {
			continue
		}
		if ch.Scope == scope {
			cc.TTL = mapClaudeCacheTTL(ch.TTL)
			return cc
		}
		if ch.Scope == "" && fallback == nil {
			chCopy := ch
			fallback = &chCopy
		}
	}
	if fallback != nil {
		cc.TTL = mapClaudeCacheTTL(fallback.TTL)
	}
	return cc
}

func mapClaudeCacheTTL(ttl time.Duration) anthropic.CacheControlEphemeralTTL {
	if ttl >= time.Hour {
		return anthropic.CacheControlEphemeralTTLTTL1h
	}
	return anthropic.CacheControlEphemeralTTLTTL5m
}
