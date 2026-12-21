package openai

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/tools"
)

func cacheKeyFromOptions(opts []model.Option) string {
	for _, opt := range opts {
		if ch, ok := opt.(model.CacheHint); ok && ch.Key != "" {
			return ch.Key
		}
	}
	return ""
}

func formatInlineNotice(notice string, instructions ...string) string {
	var parts []string
	if notice != "" {
		parts = append(parts, notice)
	}
	for _, inst := range instructions {
		inst = strings.TrimSpace(inst)
		if inst != "" {
			parts = append(parts, inst)
		}
	}
	return strings.Join(parts, "\n\n")
}

const (
	toolSearchCallIDPrefix = "blades_tool_load_"
	maxResponsesCallIDLen  = 64
)

func buildToolSearchCallID(afterCallID string) string {
	clean := true
	var sanitized strings.Builder
	sanitized.Grow(len(afterCallID))
	for i := 0; i < len(afterCallID); i++ {
		c := afterCallID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			sanitized.WriteByte(c)
		} else {
			clean = false
			sanitized.WriteByte('_')
		}
	}
	s := sanitized.String()
	if clean && len(toolSearchCallIDPrefix)+len(s) <= maxResponsesCallIDLen {
		return toolSearchCallIDPrefix + s
	}
	sum := sha256.Sum256([]byte(afterCallID))
	suffix := hex.EncodeToString(sum[:6]) // 12 hex chars
	maxBody := maxResponsesCallIDLen - len(toolSearchCallIDPrefix) - 1 - len(suffix)
	if len(s) > maxBody {
		s = s[:maxBody]
	}
	return toolSearchCallIDPrefix + s + "_" + suffix
}

type chatInlineToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

func formatChatToolsAddedBlock(notice string, anchor model.ResolvedToolAnchor) (string, error) {
	var b strings.Builder
	b.WriteString("<tools_added>\n")
	if header := formatInlineNotice(notice, anchor.Instructions); header != "" {
		b.WriteString(header)
		b.WriteByte('\n')
	}
	for _, spec := range anchor.Tools {
		params := map[string]any{"type": "object"}
		if spec.InputSchema != nil {
			if m := schemaToMap(spec.InputSchema); len(m) > 0 {
				params = m
			}
		}
		line, err := json.Marshal(chatInlineToolSpec{
			Name:        spec.Name,
			Description: spec.Description,
			Parameters:  params,
		})
		if err != nil {
			return "", err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	b.WriteString("</tools_added>")
	return b.String(), nil
}

func mergeAnchorToolsAndInstructions(anchors []model.ResolvedToolAnchor) ([]tools.ToolSpec, []string) {
	var (
		specs        []tools.ToolSpec
		instructions []string
	)
	for _, a := range anchors {
		specs = append(specs, a.Tools...)
		if a.Instructions != "" {
			instructions = append(instructions, a.Instructions)
		}
	}
	return specs, instructions
}
