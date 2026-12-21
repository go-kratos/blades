package activator

import (
	"encoding/xml"
	"fmt"
	"strings"
)

// DefaultSystemInstruction explains how on-demand toolkits in <available_tools>
// are discovered and activated via the default activate_tools tool.
var DefaultSystemInstruction = defaultSystemInstruction(DefaultToolName)

func defaultSystemInstruction(toolName string) string {
	return fmt.Sprintf(`Not all tools are loaded by default. Use %s to enable relevant toolkits from <available_tools> before calling their tools.

Follow these rules:
1. Plan ahead: identify all toolkits needed for the current request and activate them together in a single %s call with a concise reason.
2. Only activate toolkits relevant to the user's request.
3. Once activated, the toolkit's tools become callable in the next turn; do not re-activate already active toolkits.`, toolName, toolName)
}

var xmlDelimiterReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
)

type availableToolsXML struct {
	XMLName     xml.Name           `xml:"available_tools"`
	Description string             `xml:"description,attr"`
	Tools       []availableToolXML `xml:"tool"`
}

type availableToolXML struct {
	Identifier  string `xml:"identifier,attr"`
	Name        string `xml:"name,attr"`
	Description string `xml:",innerxml"`
}

// FormatEntriesAsXML renders the compact <available_tools> discovery catalog
// referencing DefaultToolName ("activate_tools").
func FormatEntriesAsXML(entries []Entry) string {
	return FormatEntriesAsXMLWithTool(entries, DefaultToolName)
}

// FormatEntriesAsXMLWithTool renders the compact <available_tools> discovery
// catalog referencing the given activation tool name.
func FormatEntriesAsXMLWithTool(entries []Entry, toolName string) string {
	resolvedTool := strings.TrimSpace(toolName)
	if resolvedTool == "" {
		resolvedTool = DefaultToolName
	}
	doc := availableToolsXML{
		Description: fmt.Sprintf(
			"These tools are available on demand but not yet active. Call %s to enable them when needed.",
			resolvedTool,
		),
		Tools: make([]availableToolXML, 0, len(entries)),
	}
	for _, entry := range entries {
		if strings.TrimSpace(entry.ID) == "" {
			continue
		}
		name := entry.Name
		if strings.TrimSpace(name) == "" {
			name = entry.ID
		}
		doc.Tools = append(doc.Tools, availableToolXML{
			Identifier:  entry.ID,
			Name:        name,
			Description: xmlDelimiterReplacer.Replace(entry.Description),
		})
	}
	encoded, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return ""
	}
	return string(encoded)
}
