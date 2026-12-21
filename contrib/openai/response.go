package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/jsonrepair"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tools"
	"github.com/go-kratos/feature"
	openai "github.com/openai/openai-go/v3"
	sdkoption "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

var ErrResponseRequestNil = errors.New("openai/response: request is nil")

type ResponsesConfig struct {
	BaseURL            string
	APIKey             string
	MaxOutputTokens    int64
	Temperature        float64
	TopP               float64
	Store              *bool
	PreviousResponseID string
	ExtraFields        map[string]any
	RequestOptions     []sdkoption.RequestOption
	ModelOptions       []model.Option
	ReasoningEffort    shared.ReasoningEffort
	// ContentPartEncoders extend user-content encoding for OpenAI-compatible APIs.
	ContentPartEncoders []ResponsesContentPartEncoder
	// ToolInputJSONRepairer repairs malformed completed tool input before it is
	// emitted. Nil disables repair.
	ToolInputJSONRepairer jsonrepair.Repairer
	// FeatureRegistry optionally supplies a pre-built feature registry for this provider.
	FeatureRegistry *feature.Registry
	// Features sets initial feature gate states by name (all gates default to false).
	Features map[string]bool
	// FeatureGates sets initial feature gate states from a "Name=true,Other=false" expression.
	FeatureGates string
	featureSteps []featureStep
}

// ResponsesOption configures an OpenAI Responses API model provider.
type ResponsesOption func(*ResponsesConfig)

// WithResponsesContentPartEncoders appends custom Responses API content encoders.
func WithResponsesContentPartEncoders(encoders ...ResponsesContentPartEncoder) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.ContentPartEncoders = append(c.ContentPartEncoders, encoders...)
	}
}

// WithResponsesConfig applies a full ResponsesConfig value.
func WithResponsesConfig(config ResponsesConfig) ResponsesOption {
	return func(c *ResponsesConfig) {
		*c = config
	}
}

// WithResponsesBaseURL sets a custom API base URL.
func WithResponsesBaseURL(baseURL string) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.BaseURL = baseURL
	}
}

// WithResponsesAPIKey sets the API key.
func WithResponsesAPIKey(apiKey string) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.APIKey = apiKey
	}
}

// WithResponsesRequestOptions appends SDK request options.
func WithResponsesRequestOptions(opts ...sdkoption.RequestOption) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.RequestOptions = append(c.RequestOptions, opts...)
	}
}

// WithResponsesParallelToolCalls configures whether the model may emit multiple tool calls in one response.
func WithResponsesParallelToolCalls(enabled bool) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.ModelOptions = model.MergeOptions(c.ModelOptions, []model.Option{
			model.ParallelToolCalls{Enabled: enabled},
		})
	}
}

// WithResponsesToolInputJSONRepairer configures receive-side repair for
// malformed tool input JSON. Nil disables repair.
func WithResponsesToolInputJSONRepairer(repairer jsonrepair.Repairer) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.ToolInputJSONRepairer = repairer
	}
}

// WithResponsesStore configures whether OpenAI stores generated responses for later retrieval.
func WithResponsesStore(store bool) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.Store = &store
	}
}

// WithResponsesPreviousResponseID uses OpenAI server-side response chaining.
// Leave unset to send Blades-managed full-history input.
func WithResponsesPreviousResponseID(id string) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.PreviousResponseID = id
	}
}

// WithResponsesFeatures overrides feature gates on this Responses provider instance.
// Supported gates: model.FeaturePromptCache, model.FeatureInlineTools, model.FeatureInlineToolsSearch.
// If both FeatureInlineToolsSearch and FeatureInlineTools are enabled, FeatureInlineToolsSearch
// takes precedence as the explicit wire-format override.
func WithResponsesFeatures(gates map[string]bool) ResponsesOption {
	cloned := make(map[string]bool, len(gates))
	for k, v := range gates {
		cloned[k] = v
	}
	return func(c *ResponsesConfig) {
		c.featureSteps = append(c.featureSteps, func(reg *feature.Registry) error {
			return model.ApplyFeatures(reg, cloned)
		})
	}
}

// WithResponsesFeatureGates applies a comma-separated "Name=true,Other=false" feature
// gate expression to this Responses provider instance.
func WithResponsesFeatureGates(expr string) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.featureSteps = append(c.featureSteps, func(reg *feature.Registry) error {
			return model.ApplyFeatureGates(reg, expr)
		})
	}
}

// WithResponsesFeatureRegistry binds a caller-managed *feature.Registry to this Responses provider.
func WithResponsesFeatureRegistry(reg *feature.Registry) ResponsesOption {
	return func(c *ResponsesConfig) {
		c.FeatureRegistry = reg
	}
}

// NewResponses constructs an OpenAI Responses API provider. The API key is read
// from the SDK default environment variables unless WithResponsesAPIKey is used.
func NewResponses(modelName string, opts ...ResponsesOption) model.Provider {
	config := ResponsesConfig{ToolInputJSONRepairer: jsonrepair.New()}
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
		Description: "Enable Responses API prompt_cache_key mapping from model.CacheHint",
	})
	featInlineTools := ensureFeature(reg, model.FeatureSpec{
		Name:        model.FeatureInlineTools,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Declare anchored tools inline via Responses developer additional_tools items",
	})
	featInlineToolsSearch := ensureFeature(reg, model.FeatureSpec{
		Name:        model.FeatureInlineToolsSearch,
		Default:     false,
		Stage:       feature.StageAlpha,
		Description: "Declare anchored tools inline via synthetic client tool_search_call/tool_search_output items",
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
	return &responseModel{
		model:                 modelName,
		config:                config,
		client:                openai.NewClient(sdkOpts...),
		features:              reg,
		featPromptCache:       featPromptCache,
		featInlineTools:       featInlineTools,
		featInlineToolsSearch: featInlineToolsSearch,
		featureErr:            featureErr,
	}
}

// responseModel implements model.Provider for OpenAI Responses API models.
type responseModel struct {
	model                 string
	config                ResponsesConfig
	client                openai.Client
	features              *feature.Registry
	featPromptCache       *feature.Feature
	featInlineTools       *feature.Feature
	featInlineToolsSearch *feature.Feature
	featureErr            error
}

var _ model.Provider = (*responseModel)(nil)

// Name returns the model name.
func (m *responseModel) Name() string {
	return m.model
}

// Generate executes a non-streaming Responses API request.
func (m *responseModel) Generate(ctx context.Context, req *model.Request) (*model.Response, error) {
	params, err := m.toResponseParams(false, req)
	if err != nil {
		return nil, err
	}
	apiResponse, err := m.client.Responses.New(ctx, params)
	if err != nil {
		return nil, err
	}
	return responseToModelResponse(apiResponse, m.config.ToolInputJSONRepairer)
}

// Stream streams Responses API events as model chunks.
func (m *responseModel) Stream(ctx context.Context, req *model.Request) iter.Seq2[*model.Chunk, error] {
	return func(yield func(*model.Chunk, error) bool) {
		params, err := m.toResponseParams(true, req)
		if err != nil {
			yield(nil, err)
			return
		}
		streaming := m.client.Responses.NewStreaming(ctx, params)
		defer streaming.Close()

		seenToolCall := make(map[string]struct{})
		for streaming.Next() {
			event := streaming.Current()
			chunk, err := responseStreamEventToChunk(event, seenToolCall, m.config.ToolInputJSONRepairer)
			if err != nil {
				yield(nil, err)
				return
			}
			if chunk == nil || (len(chunk.Parts) == 0 && chunk.StopReason == "" && chunk.Usage == nil) {
				continue
			}
			if !yield(chunk, nil) {
				return
			}
		}
		if err := streaming.Err(); err != nil {
			yield(nil, err)
			return
		}
	}
}

func (m *responseModel) promptCacheEnabled() bool {
	return m.featPromptCache != nil && m.featPromptCache.Enabled()
}

func (m *responseModel) inlineToolsEnabled() bool {
	return m.featInlineTools != nil && m.featInlineTools.Enabled()
}

func (m *responseModel) inlineToolsSearchEnabled() bool {
	return m.featInlineToolsSearch != nil && m.featInlineToolsSearch.Enabled()
}

// toResponseParams converts a generic model request into Responses API params.
func (m *responseModel) toResponseParams(_ bool, req *model.Request) (responses.ResponseNewParams, error) {
	if m.featureErr != nil {
		return responses.ResponseNewParams{}, m.featureErr
	}
	if req == nil {
		return responses.ResponseNewParams{}, ErrResponseRequestNil
	}
	mergedOpts := model.MergeOptions(m.config.ModelOptions, req.Options)

	toolSpecs := req.Tools
	var (
		byMsgIndex map[int][]model.ResolvedToolAnchor
		notice     string
	)
	useSearch := m.inlineToolsSearchEnabled()
	useInline := m.inlineToolsEnabled()
	if useSearch || useInline {
		anchorReq := *req
		anchorReq.Options = mergedOpts
		toolSpecs, byMsgIndex, notice = model.ResolveToolAnchors(&anchorReq)
	}

	toolParams, err := toResponseTools(toolSpecs)
	if err != nil {
		return responses.ResponseNewParams{}, err
	}
	input, err := m.toResponseInputWithAnchors(req.Messages, byMsgIndex, notice, useSearch)
	if err != nil {
		return responses.ResponseNewParams{}, err
	}
	params := responses.ResponseNewParams{
		Model:     shared.ResponsesModel(m.model),
		Input:     responses.ResponseNewParamsInputUnion{OfInputItemList: input},
		Tools:     toolParams,
		Reasoning: shared.ReasoningParam{Effort: m.config.ReasoningEffort},
	}
	if req.System != "" {
		params.Instructions = param.NewOpt(req.System)
	}
	if m.config.MaxOutputTokens > 0 {
		params.MaxOutputTokens = param.NewOpt(m.config.MaxOutputTokens)
	}
	if m.config.Temperature > 0 {
		params.Temperature = param.NewOpt(m.config.Temperature)
	}
	if m.config.TopP > 0 {
		params.TopP = param.NewOpt(m.config.TopP)
	}
	if m.config.Store != nil {
		params.Store = param.NewOpt(*m.config.Store)
	}
	if m.config.PreviousResponseID != "" {
		params.PreviousResponseID = param.NewOpt(m.config.PreviousResponseID)
	}
	if len(m.config.ExtraFields) > 0 {
		params.SetExtraFields(m.config.ExtraFields)
	}
	applyResponseOptions(&params, mergedOpts)
	if m.promptCacheEnabled() {
		if key := cacheKeyFromOptions(mergedOpts); key != "" {
			params.PromptCacheKey = param.NewOpt(key)
		}
	}
	return params, nil
}

func applyResponseOptions(params *responses.ResponseNewParams, opts []model.Option) {
	for _, opt := range opts {
		switch o := opt.(type) {
		case model.ParallelToolCalls:
			params.ParallelToolCalls = param.NewOpt(o.Enabled)
		case model.ReasoningEffort:
			if o.Level != "" {
				params.Reasoning.Effort = shared.ReasoningEffort(o.Level)
			}
		case model.ResponseFormat:
			if o.Schema != nil {
				schemaParam := responses.ResponseFormatTextJSONSchemaConfigParam{
					Name:   "structured_outputs",
					Schema: schemaToMap(o.Schema),
					Strict: param.NewOpt(o.Strict),
				}
				if o.Schema.Title != "" {
					schemaParam.Name = o.Schema.Title
				}
				if o.Schema.Description != "" {
					schemaParam.Description = param.NewOpt(o.Schema.Description)
				}
				params.Text.Format = responses.ResponseFormatTextConfigUnionParam{OfJSONSchema: &schemaParam}
			}
		case model.Sampling:
			if o.Temperature != nil {
				params.Temperature = param.NewOpt(*o.Temperature)
			}
			if o.TopP != nil {
				params.TopP = param.NewOpt(*o.TopP)
			}
			if o.MaxTokens != nil {
				params.MaxOutputTokens = param.NewOpt(int64(*o.MaxTokens))
			}
		}
	}
}

func (m *responseModel) toResponseInput(messages []*model.Message) (responses.ResponseInputParam, error) {
	return m.toResponseInputWithAnchors(messages, nil, "", false)
}

func (m *responseModel) toResponseInputWithAnchors(
	messages []*model.Message,
	byMsgIndex map[int][]model.ResolvedToolAnchor,
	notice string,
	useSearch bool,
) (responses.ResponseInputParam, error) {
	input := make(responses.ResponseInputParam, 0, len(messages))
	for idx, msg := range messages {
		if msg == nil {
			continue
		}
		items, err := m.toResponseInputItemsWithAnchors(msg, byMsgIndex[idx], notice, useSearch)
		if err != nil {
			return nil, err
		}
		input = append(input, items...)
	}
	return input, nil
}

func (m *responseModel) toResponseInputItems(msg *model.Message) ([]responses.ResponseInputItemUnionParam, error) {
	return m.toResponseInputItemsWithAnchors(msg, nil, "", false)
}

func (m *responseModel) toResponseInputItemsWithAnchors(
	msg *model.Message,
	anchors []model.ResolvedToolAnchor,
	notice string,
	useSearch bool,
) ([]responses.ResponseInputItemUnionParam, error) {
	var items []responses.ResponseInputItemUnionParam
	switch msg.Role {
	case model.RoleAssistant:
		if text := textFromParts(msg.Parts); text != "" {
			items = append(items, responses.ResponseInputItemUnionParam{
				OfMessage: &responses.EasyInputMessageParam{
					Role:    responses.EasyInputMessageRoleAssistant,
					Content: responses.EasyInputMessageContentUnionParam{OfString: param.NewOpt(text)},
				},
			})
		}
		for _, part := range msg.Parts {
			if toolUse, ok := part.(content.ToolUse); ok {
				items = append(items, responses.ResponseInputItemParamOfFunctionCall(string(toolUse.Input), toolUse.ID, toolUse.Name))
			}
		}
	case model.RoleTool:
		var userParts []content.Part
		for _, part := range msg.Parts {
			if result, ok := part.(content.ToolResult); ok {
				items = append(items, responses.ResponseInputItemParamOfFunctionCallOutput(result.ID, textFromParts(result.Parts)))
				continue
			}
			userParts = append(userParts, part)
		}
		if len(anchors) > 0 {
			inlineItems, err := buildResponseInlineToolItems(anchors, notice, useSearch)
			if err != nil {
				return nil, err
			}
			items = append(items, inlineItems...)
		}
		contentParts, err := m.toResponseInputContent(userParts)
		if err != nil {
			return nil, err
		}
		if len(contentParts) > 0 {
			items = append(items, responses.ResponseInputItemParamOfMessage(contentParts, responses.EasyInputMessageRoleUser))
		}
	case model.RoleUser:
		fallthrough
	default:
		contentParts, err := m.toResponseInputContent(msg.Parts)
		if err != nil {
			return nil, err
		}
		if len(contentParts) > 0 {
			items = append(items, responses.ResponseInputItemParamOfMessage(contentParts, responses.EasyInputMessageRoleUser))
		}
	}
	return items, nil
}

type responseDeveloperNoticeItem struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type responseAdditionalToolsItem struct {
	Role  string                     `json:"role"`
	Type  string                     `json:"type"`
	Tools []responses.ToolUnionParam `json:"tools"`
}

type responseToolSearchArguments struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

type responseToolSearchCallItem struct {
	Type      string                      `json:"type"`
	CallID    string                      `json:"call_id"`
	Execution string                      `json:"execution"`
	Status    string                      `json:"status"`
	Arguments responseToolSearchArguments `json:"arguments"`
}

type responseDeferredFunctionTool struct {
	Type         string         `json:"type"`
	Name         string         `json:"name"`
	Description  string         `json:"description,omitempty"`
	Parameters   map[string]any `json:"parameters"`
	Strict       bool           `json:"strict"`
	DeferLoading bool           `json:"defer_loading"`
}

type responseToolSearchOutputItem struct {
	Type      string                         `json:"type"`
	CallID    string                         `json:"call_id"`
	Execution string                         `json:"execution"`
	Status    string                         `json:"status"`
	Tools     []responseDeferredFunctionTool `json:"tools"`
}

func buildResponseInlineToolItems(
	anchors []model.ResolvedToolAnchor,
	notice string,
	useSearch bool,
) ([]responses.ResponseInputItemUnionParam, error) {
	if useSearch {
		items := make([]responses.ResponseInputItemUnionParam, 0, len(anchors)*2)
		for _, anchor := range anchors {
			if len(anchor.Tools) == 0 {
				continue
			}
			callID := sanitizeToolSearchCallID(anchor.AfterToolCallID)
			names := make([]string, 0, len(anchor.Tools))
			deferredTools := make([]responseDeferredFunctionTool, 0, len(anchor.Tools))
			for _, spec := range anchor.Tools {
				names = append(names, spec.Name)
				schema := map[string]any{}
				if spec.InputSchema != nil {
					schema = schemaToMap(spec.InputSchema)
				}
				deferredTools = append(deferredTools, responseDeferredFunctionTool{
					Type:         "function",
					Name:         spec.Name,
					Description:  spec.Description,
					Parameters:   schema,
					Strict:       false,
					DeferLoading: true,
				})
			}
			query := ""
			for i, name := range names {
				if i > 0 {
					query += " "
				}
				query += name
			}
			items = append(items,
				param.Override[responses.ResponseInputItemUnionParam](responseToolSearchCallItem{
					Type:      "tool_search_call",
					CallID:    callID,
					Execution: "client",
					Status:    "completed",
					Arguments: responseToolSearchArguments{
						Query: query,
						Limit: len(anchor.Tools),
					},
				}),
				param.Override[responses.ResponseInputItemUnionParam](responseToolSearchOutputItem{
					Type:      "tool_search_output",
					CallID:    callID,
					Execution: "client",
					Status:    "completed",
					Tools:     deferredTools,
				}),
			)
		}
		return items, nil
	}

	specs, instructions := mergeAnchorToolsAndInstructions(anchors)
	converted, err := toResponseTools(specs)
	if err != nil {
		return nil, err
	}
	var items []responses.ResponseInputItemUnionParam
	if header := formatInlineNotice(notice, instructions...); header != "" {
		items = append(items, param.Override[responses.ResponseInputItemUnionParam](responseDeveloperNoticeItem{
			Role:    "developer",
			Content: header,
		}))
	}
	items = append(items, param.Override[responses.ResponseInputItemUnionParam](responseAdditionalToolsItem{
		Role:  "developer",
		Type:  "additional_tools",
		Tools: converted,
	}))
	return items, nil
}

func (m *responseModel) toResponseInputContent(parts []content.Part) (responses.ResponseInputMessageContentListParam, error) {
	out := make(responses.ResponseInputMessageContentListParam, 0, len(parts))
	for _, part := range parts {
		encoded, err := m.encodeContentPart(part)
		if err != nil {
			return nil, err
		}
		out = append(out, encoded)
	}
	return out, nil
}

func (m *responseModel) encodeContentPart(part content.Part) (responses.ResponseInputContentUnionParam, error) {
	for _, encoder := range m.config.ContentPartEncoders {
		if encoder == nil {
			continue
		}
		encoded, handled, err := encoder.EncodeResponsesContentPart(part)
		if err != nil {
			return responses.ResponseInputContentUnionParam{}, fmt.Errorf("openai/responses: encode content part %q with %T: %w", contentPartKind(part), encoder, err)
		}
		if handled {
			return encoded, nil
		}
	}

	switch v := part.(type) {
	case content.Text:
		return responses.ResponseInputContentParamOfInputText(v.Text), nil
	case content.FileRefPart:
		if mimeKind(v.MIME) == "image" {
			return responses.ResponseInputContentUnionParam{
				OfInputImage: &responses.ResponseInputImageParam{
					FileID: param.NewOpt(v.ID),
					Detail: responses.ResponseInputImageDetailAuto,
				},
			}, nil
		}
		return responses.ResponseInputContentUnionParam{
			OfInputFile: &responses.ResponseInputFileParam{FileID: param.NewOpt(v.ID)},
		}, nil
	case content.FilePart:
		if mimeKind(v.MIME) == "image" {
			return responses.ResponseInputContentUnionParam{
				OfInputImage: &responses.ResponseInputImageParam{
					ImageURL: param.NewOpt(v.URI),
					Detail:   responses.ResponseInputImageDetailAuto,
				},
			}, nil
		}
		return responses.ResponseInputContentUnionParam{
			OfInputFile: &responses.ResponseInputFileParam{
				FileURL:  param.NewOpt(v.URI),
				Filename: param.NewOpt(v.Filename),
			},
		}, nil
	case content.DataPart:
		if mimeKind(v.MIME) == "image" {
			imageURL := "data:" + v.MIME + ";base64," + base64.StdEncoding.EncodeToString(v.Bytes)
			return responses.ResponseInputContentUnionParam{
				OfInputImage: &responses.ResponseInputImageParam{
					ImageURL: param.NewOpt(imageURL),
					Detail:   responses.ResponseInputImageDetailAuto,
				},
			}, nil
		}
		fileData := base64.StdEncoding.EncodeToString(v.Bytes)
		if v.MIME != "" {
			fileData = "data:" + v.MIME + ";base64," + fileData
		}
		return responses.ResponseInputContentUnionParam{
			OfInputFile: &responses.ResponseInputFileParam{
				FileData: param.NewOpt(fileData),
				Filename: param.NewOpt(v.Filename),
			},
		}, nil
	}
	return responses.ResponseInputContentUnionParam{}, unsupportedContentPart("responses", part)
}

func toResponseTools(toolSpecs []tools.ToolSpec) ([]responses.ToolUnionParam, error) {
	if len(toolSpecs) == 0 {
		return nil, nil
	}
	params := make([]responses.ToolUnionParam, 0, len(toolSpecs))
	for _, spec := range toolSpecs {
		schema := map[string]any{}
		if spec.InputSchema != nil {
			schema = schemaToMap(spec.InputSchema)
		}
		fn := responses.ToolParamOfFunction(spec.Name, schema, false)
		if spec.Description != "" && fn.OfFunction != nil {
			fn.OfFunction.Description = param.NewOpt(spec.Description)
		}
		params = append(params, fn)
	}
	return params, nil
}

func responseToModelResponse(resp *responses.Response, repairer jsonrepair.Repairer) (*model.Response, error) {
	if resp == nil {
		return &model.Response{
			Message:    &model.Message{Role: model.RoleAssistant},
			StopReason: model.StopEnd,
		}, nil
	}
	if resp.Status == responses.ResponseStatusFailed {
		return nil, responseFailedError(*resp)
	}
	parts, err := responseOutputToParts(resp.Output, repairer)
	if err != nil {
		return nil, err
	}
	return &model.Response{
		Message:    &model.Message{Role: model.RoleAssistant, Parts: parts},
		StopReason: responseStopReason(*resp),
		Usage:      responseUsageToModel(resp.Usage),
	}, nil
}

func responseOutputToParts(items []responses.ResponseOutputItemUnion, repairer jsonrepair.Repairer) ([]content.Part, error) {
	parts := make([]content.Part, 0, len(items))
	for _, item := range items {
		switch item.Type {
		case "message":
			for _, c := range item.Content {
				switch c.Type {
				case "output_text":
					if c.Text != "" {
						parts = append(parts, content.Text{Text: c.Text})
					}
				case "refusal":
					if c.Refusal != "" {
						parts = append(parts, content.Text{Text: c.Refusal})
					}
				}
			}
		case "function_call":
			if item.Name == "" {
				continue
			}
			input, err := normalizeToolInputJSON([]byte(item.Arguments), repairer)
			if err != nil {
				return nil, fmt.Errorf("openai/response: invalid tool input JSON for tool %q (%s): %w", item.Name, item.CallID, err)
			}
			parts = append(parts, content.ToolUse{
				ID:    item.CallID,
				Name:  item.Name,
				Input: json.RawMessage(input),
			})
		case "reasoning":
			reasoning := item.AsReasoning()
			for _, c := range reasoning.Content {
				if c.Text != "" {
					parts = append(parts, content.Thinking{Text: c.Text})
				}
			}
			summary := reasoning.Summary
			if len(summary) == 0 {
				summary = item.Summary
			}
			for _, s := range summary {
				if s.Text != "" {
					parts = append(parts, content.Thinking{Text: s.Text})
				}
			}
		}
	}
	return parts, nil
}

func responseStreamEventToChunk(event responses.ResponseStreamEventUnion, seenToolCall map[string]struct{}, repairer jsonrepair.Repairer) (*model.Chunk, error) {
	switch event.Type {
	case "response.output_text.delta":
		if event.Delta == "" {
			return nil, nil
		}
		return &model.Chunk{Parts: []content.Part{content.Text{Text: event.Delta}}}, nil
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
		if event.Delta == "" {
			return nil, nil
		}
		return &model.Chunk{Parts: []content.Part{content.Thinking{Text: event.Delta}}}, nil
	case "response.function_call_arguments.done":
		return nil, nil
	case "response.output_item.done":
		if event.Item.Type != "function_call" {
			return nil, nil
		}
		if event.Item.Name == "" {
			return nil, nil
		}
		id := event.Item.CallID
		if id == "" {
			id = event.Item.ID
		}
		if id == "" {
			return nil, nil
		}
		if _, ok := seenToolCall[id]; ok {
			return nil, nil
		}
		input, err := normalizeToolInputJSON([]byte(event.Item.Arguments), repairer)
		if err != nil {
			return nil, fmt.Errorf("openai/response: invalid tool input JSON for tool %q (%s): %w", event.Item.Name, id, err)
		}
		seenToolCall[id] = struct{}{}
		return &model.Chunk{
			Parts: []content.Part{
				content.ToolUse{ID: id, Name: event.Item.Name, Input: json.RawMessage(input)},
			},
			StopReason: model.StopToolUse,
		}, nil
	case "response.completed":
		resp := event.Response
		stopReason := responseStopReason(resp)
		if stopReason == model.StopEnd && len(seenToolCall) > 0 {
			stopReason = model.StopToolUse
		}
		return &model.Chunk{
			StopReason: stopReason,
			Usage:      responseUsagePtrToModel(resp.Usage),
		}, nil
	case "response.incomplete":
		resp := event.Response
		stopReason := responseStopReason(resp)
		if stopReason == model.StopEnd && len(seenToolCall) > 0 {
			stopReason = model.StopToolUse
		}
		return &model.Chunk{
			StopReason: stopReason,
			Usage:      responseUsagePtrToModel(resp.Usage),
		}, nil
	case "response.failed":
		resp := event.Response
		return nil, responseFailedError(resp)
	case "error":
		if event.Param != "" {
			return nil, fmt.Errorf("openai/response: stream error: %s: %s (%s)", event.Code, event.Message, event.Param)
		}
		return nil, fmt.Errorf("openai/response: stream error: %s: %s", event.Code, event.Message)
	default:
		return nil, nil
	}
}

func responseFailedError(resp responses.Response) error {
	if resp.Error.Message == "" {
		return errors.New("openai/response: response failed")
	}
	return fmt.Errorf("openai/response: response failed: %s", resp.Error.Message)
}

func responseStopReason(resp responses.Response) model.StopReason {
	reason := mapResponseStopReason(resp.Status, resp.IncompleteDetails)
	if reason == model.StopEnd && responseOutputHasToolUse(resp.Output) {
		return model.StopToolUse
	}
	return reason
}

func mapResponseStopReason(status responses.ResponseStatus, details responses.ResponseIncompleteDetails) model.StopReason {
	switch status {
	case responses.ResponseStatusIncomplete:
		switch details.Reason {
		case "max_output_tokens":
			return model.StopMaxTokens
		case "content_filter":
			return model.StopSafety
		default:
			return model.StopEnd
		}
	case responses.ResponseStatusFailed, responses.ResponseStatusCancelled:
		return model.StopReason(status)
	default:
		return model.StopEnd
	}
}

func responseOutputHasToolUse(items []responses.ResponseOutputItemUnion) bool {
	for _, item := range items {
		if item.Type == "function_call" {
			return true
		}
	}
	return false
}

func responseUsageToModel(usage responses.ResponseUsage) model.Usage {
	return model.Usage{
		InputCachedTokens:     usage.InputTokensDetails.CachedTokens,
		InputCacheMissTokens:  usage.InputTokens - usage.InputTokensDetails.CachedTokens,
		OutputReasoningTokens: usage.OutputTokensDetails.ReasoningTokens,
		TotalInputTokens:      usage.InputTokens,
		TotalOutputTokens:     usage.OutputTokens,
		TotalTokens:           usage.TotalTokens,
		Raw:                   rawUsageJSON(usage.RawJSON()),
	}
}

func responseUsagePtrToModel(usage responses.ResponseUsage) *model.Usage {
	m := responseUsageToModel(usage)
	if m.TotalInputTokens == 0 && m.TotalOutputTokens == 0 && m.TotalTokens == 0 && len(m.Raw) == 0 {
		return nil
	}
	return &m
}

func schemaToMap(schema any) map[string]any {
	if schema == nil {
		return nil
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}
