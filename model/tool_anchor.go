package model

import (
	"bytes"
	"encoding/json"
	"strings"
	"text/template"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/tools"
)

// DefaultIncrementalToolsNotice precedes anchored inline tool batches when
// ToolAnchors.Notice is empty, preventing models from treating an incremental
// batch as a full replacement of previously declared tools.
// Aligned verbatim with OpenAI Codex (`codex-rs/prompts/src/model_messages/incremental_tools.rs`).
const DefaultIncrementalToolsNotice = "This is an incremental tools update. Previously declared tools remain available for direct calls unless explicitly marked unavailable. If a tool is redefined here, its latest definition replaces the earlier one."

// ToolAnchor associates a batch of tools in Request.Tools with the ToolResult
// call ID that introduced them.
type ToolAnchor struct {
	AfterToolCallID string
	ToolNames       []string
	Instructions    string // Optional short guidance accompanying this tool batch.
}

// ToolAnchors is a sealed model.Option hint for inline tool declarations.
// Providers ignore it unless inline tools or an explicit anchoring mode is enabled.
type ToolAnchors struct {
	Anchors []ToolAnchor
	Notice  string
}

func (ToolAnchors) option() {}

// ResolvedToolAnchor holds concrete ToolSpecs anchored at a single message index.
type ResolvedToolAnchor struct {
	AfterToolCallID string
	Tools           []tools.ToolSpec
	Instructions    string
}

// ResolveToolAnchors splits req.Tools into top-level baseline tools and
// per-message inline batches using purely structural validation:
//  1. AfterToolCallID must exist as a paired content.ToolUse (assistant) and
//     content.ToolResult (tool) in req.Messages.
//  2. Every ToolName must exist in req.Tools (deduplicated; first anchor wins).
//  3. Per-anchor fallback: if an anchor's message was compacted or truncated
//     away, only that anchor is skipped so its tools remain safely in baseline,
//     while surviving later anchors still anchor cleanly.
//  4. If anchoring would leave baseline empty (or no valid anchors remain),
//     returns (req.Tools, nil, "").
func ResolveToolAnchors(req *Request) (baseline []tools.ToolSpec, byMsgIndex map[int][]ResolvedToolAnchor, notice string) {
	if req == nil {
		return nil, nil, ""
	}
	if len(req.Tools) == 0 {
		return req.Tools, nil, ""
	}

	var (
		allAnchors   []ToolAnchor
		customNotice string
	)
	for _, opt := range req.Options {
		ta, ok := opt.(ToolAnchors)
		if !ok {
			continue
		}
		allAnchors = append(allAnchors, ta.Anchors...)
		if ta.Notice != "" {
			customNotice = ta.Notice
		}
	}
	if len(allAnchors) == 0 {
		return req.Tools, nil, ""
	}

	toolResultMsgIdx := pairedToolResultMessageIndices(req.Messages)
	if len(toolResultMsgIdx) == 0 {
		return req.Tools, nil, ""
	}

	specByName := make(map[string]tools.ToolSpec, len(req.Tools))
	for _, spec := range req.Tools {
		if spec.Name != "" {
			specByName[spec.Name] = spec
		}
	}

	claimedTools := make(map[string]struct{})
	anchoredTools := make(map[string]struct{})
	byMsgIndex = make(map[int][]ResolvedToolAnchor)

	for _, anchor := range allAnchors {
		msgIdx, validAnchor := toolResultMsgIdx[anchor.AfterToolCallID]
		if anchor.AfterToolCallID == "" {
			validAnchor = false
		}
		var batchSpecs []tools.ToolSpec
		for _, name := range anchor.ToolNames {
			spec, exists := specByName[name]
			if !exists {
				continue
			}
			if _, claimed := claimedTools[name]; claimed {
				continue
			}
			claimedTools[name] = struct{}{}
			if validAnchor {
				anchoredTools[name] = struct{}{}
				batchSpecs = append(batchSpecs, spec)
			}
		}
		if !validAnchor || len(batchSpecs) == 0 {
			continue
		}
		byMsgIndex[msgIdx] = appendOrMergeResolvedAnchor(byMsgIndex[msgIdx], ResolvedToolAnchor{
			AfterToolCallID: anchor.AfterToolCallID,
			Tools:           batchSpecs,
			Instructions:    anchor.Instructions,
		})
	}

	if len(byMsgIndex) == 0 || len(anchoredTools) == 0 {
		return req.Tools, nil, ""
	}

	baseline = make([]tools.ToolSpec, 0, len(req.Tools))
	for _, spec := range req.Tools {
		if _, anchored := anchoredTools[spec.Name]; !anchored {
			baseline = append(baseline, spec)
		}
	}
	if len(baseline) == 0 {
		return req.Tools, nil, ""
	}

	notice = DefaultIncrementalToolsNotice
	if customNotice != "" {
		notice = customNotice
	}
	return baseline, byMsgIndex, notice
}

func pairedToolResultMessageIndices(messages []*Message) map[string]int {
	seenToolUse := make(map[string]struct{})
	toolResultMsgIdx := make(map[string]int)
	for idx, msg := range messages {
		if msg == nil {
			continue
		}
		switch msg.Role {
		case RoleAssistant:
			for _, part := range msg.Parts {
				if tu, ok := part.(content.ToolUse); ok && tu.ID != "" {
					seenToolUse[tu.ID] = struct{}{}
				}
			}
		case RoleTool:
			for _, part := range msg.Parts {
				if tr, ok := part.(content.ToolResult); ok && tr.ID != "" {
					if _, paired := seenToolUse[tr.ID]; !paired {
						continue
					}
					if _, exists := toolResultMsgIdx[tr.ID]; !exists {
						toolResultMsgIdx[tr.ID] = idx
					}
				}
			}
		}
	}
	return toolResultMsgIdx
}

func appendOrMergeResolvedAnchor(existing []ResolvedToolAnchor, next ResolvedToolAnchor) []ResolvedToolAnchor {
	for i := range existing {
		if existing[i].AfterToolCallID == next.AfterToolCallID {
			existing[i].Tools = append(existing[i].Tools, next.Tools...)
			if next.Instructions != "" {
				if existing[i].Instructions == "" {
					existing[i].Instructions = next.Instructions
				} else {
					existing[i].Instructions = strings.Join([]string{existing[i].Instructions, next.Instructions}, "\n")
				}
			}
			return existing
		}
	}
	return append(existing, next)
}

type inlineToolsAddedSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

var toolsAddedBlockTmpl = template.Must(template.New("tools_added").Parse("<tools_added>\n{{range .}}{{.}}\n{{end}}</tools_added>"))

func FormatToolsAddedBlock(notice string, anchor ResolvedToolAnchor) (string, error) {
	lines := make([]string, 0, len(anchor.Tools)+1)
	if header := joinInlineHeader(notice, anchor.Instructions); header != "" {
		lines = append(lines, header)
	}
	for _, spec := range anchor.Tools {
		params := marshalSchemaOrDefault(spec.InputSchema)
		line, err := json.Marshal(inlineToolsAddedSpec{
			Name:        spec.Name,
			Description: spec.Description,
			Parameters:  params,
		})
		if err != nil {
			return "", err
		}
		lines = append(lines, string(line))
	}
	var buf bytes.Buffer
	if err := toolsAddedBlockTmpl.Execute(&buf, lines); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func AppendToolsAddedText(base, addedBlock string) string {
	if addedBlock == "" {
		return base
	}
	if base == "" {
		return addedBlock
	}
	return base + "\n" + addedBlock
}

func joinInlineHeader(notice string, instructions ...string) string {
	var parts []string
	if notice != "" {
		parts = append(parts, notice)
	}
	for _, inst := range instructions {
		trimmed := strings.TrimSpace(inst)
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n\n")
}

func marshalSchemaOrDefault(schema any) map[string]any {
	fallback := map[string]any{"type": "object"}
	if schema == nil {
		return fallback
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return fallback
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || len(m) == 0 {
		return fallback
	}
	return m
}
