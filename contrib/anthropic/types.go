package anthropic

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/jsonrepair"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tools"
)

// convertPartsToContent converts Blades parts to Claude ContentBlockParamUnion.
func convertPartsToContent(parts []content.Part) []anthropic.ContentBlockParamUnion {
	var out []anthropic.ContentBlockParamUnion
	for _, part := range parts {
		switch p := part.(type) {
		case content.Text:
			out = append(out, anthropic.NewTextBlock(p.Text))
		case content.Thinking:
			out = append(out, anthropic.NewThinkingBlock(string(p.Signature), p.Text))
		case content.ToolUse:
			out = append(out, anthropic.NewToolUseBlock(p.ID, decodeToolInput(p.Input), p.Name))
		case content.ToolResult:
			out = append(out, anthropic.NewToolResultBlock(p.ID, textFromParts(p.Parts), p.IsError))
		case content.FilePart:
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.MIME)), "image/") {
				out = append(out, anthropic.NewImageBlock(anthropic.URLImageSourceParam{URL: p.URI}))
			}
		case content.DataPart:
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.MIME)), "image/") {
				out = append(out, anthropic.NewImageBlockBase64(p.MIME, base64.StdEncoding.EncodeToString(p.Bytes)))
			}
		}
	}
	return out
}

func convertToolRolePartsToContent(
	parts []content.Part,
	anchors []model.ResolvedToolAnchor,
	notice string,
) ([]anthropic.ContentBlockParamUnion, error) {
	if len(anchors) == 0 {
		return convertPartsToContent(parts), nil
	}
	anchorByCallID := make(map[string]model.ResolvedToolAnchor, len(anchors))
	for _, a := range anchors {
		anchorByCallID[a.AfterToolCallID] = a
	}
	var out []anthropic.ContentBlockParamUnion
	for _, part := range parts {
		result, ok := part.(content.ToolResult)
		if !ok {
			out = append(out, convertPartsToContent([]content.Part{part})...)
			continue
		}
		resultText := textFromParts(result.Parts)
		if anchor, anchored := anchorByCallID[result.ID]; anchored {
			addedBlock, err := model.FormatToolsAddedBlock(notice, anchor)
			if err != nil {
				return nil, err
			}
			resultText = model.AppendToolsAddedText(resultText, addedBlock)
		}
		out = append(out, anthropic.NewToolResultBlock(result.ID, resultText, result.IsError))
	}
	return out, nil
}

// convertBladesToolsToClaude converts Blades tool specs to Claude ToolUnionParams.
func convertBladesToolsToClaude(toolSpecs []tools.ToolSpec) ([]anthropic.ToolUnionParam, error) {
	toolParams, err := convertBladesToolsToClaudeParams(toolSpecs)
	if err != nil {
		return nil, err
	}
	claudeTools := make([]anthropic.ToolUnionParam, 0, len(toolParams))
	for i := range toolParams {
		toolParam := toolParams[i]
		claudeTools = append(claudeTools, anthropic.ToolUnionParam{OfTool: &toolParam})
	}
	return claudeTools, nil
}

func convertBladesToolsToClaudeParams(toolSpecs []tools.ToolSpec) ([]anthropic.ToolParam, error) {
	claudeTools := make([]anthropic.ToolParam, 0, len(toolSpecs))
	for _, spec := range toolSpecs {
		var inputSchema anthropic.ToolInputSchemaParam
		if spec.InputSchema != nil {
			schemaBytes, err := json.Marshal(spec.InputSchema)
			if err != nil {
				return nil, fmt.Errorf("marshaling tool schema: %w", err)
			}
			if err := json.Unmarshal(schemaBytes, &inputSchema); err != nil {
				return nil, fmt.Errorf("unmarshaling tool schema: %w", err)
			}
		}
		toolParam := anthropic.ToolParam{
			Name:        spec.Name,
			InputSchema: inputSchema,
		}
		if spec.Description != "" {
			toolParam.Description = anthropic.String(spec.Description)
		}
		claudeTools = append(claudeTools, toolParam)
	}
	return claudeTools, nil
}

// convertClaudeToBlades converts a Claude Message to Blades model.Response.
func convertClaudeToBlades(message *anthropic.Message) (*model.Response, error) {
	resp := &model.Response{
		Message:    &model.Message{Role: model.RoleAssistant},
		Usage:      claudeUsageToModel(message.Usage),
		StopReason: mapClaudeStopReason(message.StopReason),
	}
	for _, block := range message.Content {
		switch b := block.AsAny().(type) {
		case anthropic.TextBlock:
			resp.Message.Parts = append(resp.Message.Parts, content.Text{Text: b.Text})
		case anthropic.ThinkingBlock:
			resp.Message.Parts = append(resp.Message.Parts, content.Thinking{Text: b.Thinking, Signature: []byte(b.Signature)})
		case anthropic.ToolUseBlock:
			resp.Message.Parts = append(resp.Message.Parts, content.ToolUse{
				ID:    b.ID,
				Name:  b.Name,
				Input: json.RawMessage(b.Input),
			})
		}
	}
	if resp.StopReason == "" {
		resp.StopReason = model.StopEnd
	}
	return resp, nil
}

// convertStreamDeltaToChunk converts a Claude ContentBlockDeltaEvent to a model chunk.
func convertStreamDeltaToChunk(event anthropic.ContentBlockDeltaEvent) *model.Chunk {
	chunk := &model.Chunk{}
	switch delta := event.Delta.AsAny().(type) {
	case anthropic.TextDelta:
		chunk.Parts = append(chunk.Parts, content.Text{Text: delta.Text})
	case anthropic.ThinkingDelta:
		chunk.Parts = append(chunk.Parts, content.Thinking{Text: delta.Thinking})
	case anthropic.SignatureDelta:
		chunk.Parts = append(chunk.Parts, content.Thinking{Signature: []byte(delta.Signature)})
	}
	return chunk
}

// streamAccumulator avoids anthropic-sdk-go Message.Accumulate for now because
// the SDK can marshal invalid json.RawMessage while accumulating streamed tool
// input deltas. Remove this local path after the upstream issues are fixed:
// https://github.com/anthropics/anthropic-sdk-go/issues/164
// https://github.com/anthropics/anthropic-sdk-go/issues/255
type streamAccumulator struct {
	tools                 map[int64]*streamToolAccumulator
	toolOrder             []int64
	stopReason            model.StopReason
	toolInputJSONRepairer jsonrepair.Repairer
	// startUsage is message_start's usage; some gateways report input counts only there.
	startUsage anthropic.Usage
}

type streamToolAccumulator struct {
	id       string
	name     string
	input    []byte
	hasDelta bool
	done     bool
}

func newStreamAccumulator(repairer jsonrepair.Repairer) *streamAccumulator {
	return &streamAccumulator{
		tools:                 make(map[int64]*streamToolAccumulator),
		stopReason:            model.StopEnd,
		toolInputJSONRepairer: repairer,
	}
}

func (a *streamAccumulator) startContentBlock(event anthropic.ContentBlockStartEvent) {
	block, ok := event.ContentBlock.AsAny().(anthropic.ToolUseBlock)
	if !ok {
		return
	}
	input := append([]byte(nil), block.Input...)
	if len(input) == 0 {
		input = []byte("{}")
	}
	a.tools[event.Index] = &streamToolAccumulator{
		id:    block.ID,
		name:  block.Name,
		input: input,
	}
	a.toolOrder = append(a.toolOrder, event.Index)
}

func (a *streamAccumulator) deltaContentBlock(event anthropic.ContentBlockDeltaEvent) error {
	delta, ok := event.Delta.AsAny().(anthropic.InputJSONDelta)
	if !ok || delta.PartialJSON == "" {
		return nil
	}
	block, ok := a.tools[event.Index]
	if !ok {
		return nil
	}
	if !block.hasDelta && string(block.input) == "{}" {
		block.input = []byte(delta.PartialJSON)
		block.hasDelta = true
		return nil
	}
	block.input = append(block.input, []byte(delta.PartialJSON)...)
	block.hasDelta = true
	return nil
}

func (a *streamAccumulator) stopContentBlock(event anthropic.ContentBlockStopEvent) error {
	block, ok := a.tools[event.Index]
	if !ok {
		return nil
	}
	return a.finishToolBlock(block)
}

func (a *streamAccumulator) finishToolBlock(block *streamToolAccumulator) error {
	if len(block.input) == 0 {
		block.input = []byte("{}")
	}
	var decoded any
	if err := json.Unmarshal(block.input, &decoded); err != nil {
		if a.toolInputJSONRepairer == nil {
			return fmt.Errorf("invalid tool input JSON for tool %q (%s): %w", block.name, block.id, err)
		}
		repaired, repairErr := a.toolInputJSONRepairer.Repair(block.input)
		if repairErr != nil {
			return fmt.Errorf("invalid tool input JSON for tool %q (%s): %v; repair failed: %w", block.name, block.id, err, repairErr)
		}
		if !json.Valid(repaired.JSON) {
			return fmt.Errorf("invalid tool input JSON for tool %q (%s): %v; repair produced invalid JSON", block.name, block.id, err)
		}
		block.input = append(block.input[:0], repaired.JSON...)
	}
	block.done = true
	return nil
}

// finishStream treats a clean provider stream EOF as the terminal boundary for
// any tool block that did not receive content_block_stop.
func (a *streamAccumulator) finishStream() error {
	hasTool := false
	for _, index := range a.toolOrder {
		block := a.tools[index]
		if block == nil {
			continue
		}
		if !block.done {
			if err := a.finishToolBlock(block); err != nil {
				return err
			}
		}
		hasTool = hasTool || block.done
	}
	if hasTool && a.stopReason == model.StopEnd {
		a.stopReason = model.StopToolUse
	}
	return nil
}

func (a *streamAccumulator) messageStart(event anthropic.MessageStartEvent) {
	a.startUsage = event.Message.Usage
}

func (a *streamAccumulator) messageDelta(event anthropic.MessageDeltaEvent) model.Usage {
	a.stopReason = mapClaudeStopReason(event.Delta.StopReason)
	// Delta counts are cumulative, so an omitted or zero input count falls back to message_start's.
	usage := event.Usage
	usage.InputTokens = max(usage.InputTokens, a.startUsage.InputTokens)
	usage.CacheReadInputTokens = max(usage.CacheReadInputTokens, a.startUsage.CacheReadInputTokens)
	usage.CacheCreationInputTokens = max(usage.CacheCreationInputTokens, a.startUsage.CacheCreationInputTokens)
	return claudeDeltaUsageToModel(usage)
}

func (a *streamAccumulator) toolParts() []content.Part {
	parts := make([]content.Part, 0, len(a.toolOrder))
	for _, index := range a.toolOrder {
		block := a.tools[index]
		if block == nil || !block.done {
			continue
		}
		parts = append(parts, content.ToolUse{
			ID:    block.id,
			Name:  block.name,
			Input: json.RawMessage(append([]byte(nil), block.input...)),
		})
	}
	return parts
}

func mapClaudeStopReason(reason anthropic.StopReason) model.StopReason {
	switch reason {
	case anthropic.StopReasonToolUse:
		return model.StopToolUse
	case anthropic.StopReasonMaxTokens:
		return model.StopMaxTokens
	case anthropic.StopReasonRefusal:
		return model.StopSafety
	default:
		return model.StopEnd
	}
}

func rawUsageJSON(raw string) json.RawMessage {
	return json.RawMessage(raw)
}

func claudeUsageToModel(usage anthropic.Usage) model.Usage {
	totalInput := usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens
	return model.Usage{
		InputCachedTokens:     usage.CacheReadInputTokens,
		InputCacheMissTokens:  usage.InputTokens,
		InputWriteCacheTokens: usage.CacheCreationInputTokens,
		TotalInputTokens:      totalInput,
		TotalOutputTokens:     usage.OutputTokens,
		TotalTokens:           totalInput + usage.OutputTokens,
		Raw:                   rawUsageJSON(usage.RawJSON()),
	}
}

func claudeDeltaUsageToModel(usage anthropic.MessageDeltaUsage) model.Usage {
	totalInput := usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens
	return model.Usage{
		InputCachedTokens:     usage.CacheReadInputTokens,
		InputCacheMissTokens:  usage.InputTokens,
		InputWriteCacheTokens: usage.CacheCreationInputTokens,
		TotalInputTokens:      totalInput,
		TotalOutputTokens:     usage.OutputTokens,
		TotalTokens:           totalInput + usage.OutputTokens,
		Raw:                   rawUsageJSON(usage.RawJSON()),
	}
}

func decodeToolInput(input json.RawMessage) any {
	var decoded any
	if err := json.Unmarshal(input, &decoded); err == nil {
		return decoded
	}
	return string(input)
}

func textFromParts(parts []content.Part) string {
	var text string
	for _, part := range parts {
		if textPart, ok := part.(content.Text); ok {
			text += textPart.Text
		}
	}
	return text
}
