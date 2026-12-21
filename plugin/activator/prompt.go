package activator

import (
	"fmt"
	"html"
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
	var b strings.Builder
	b.WriteString(`<available_tools description="These tools are available on demand but not yet active. Call `)
	b.WriteString(html.EscapeString(resolvedTool))
	b.WriteString(` to enable them when needed.">`)
	for _, entry := range entries {
		if strings.TrimSpace(entry.ID) == "" {
			continue
		}
		name := entry.Name
		if strings.TrimSpace(name) == "" {
			name = entry.ID
		}
		b.WriteString("\n  <tool identifier=\"")
		b.WriteString(html.EscapeString(entry.ID))
		b.WriteString("\" name=\"")
		b.WriteString(html.EscapeString(name))
		b.WriteString("\">")
		b.WriteString(html.EscapeString(entry.Description))
		b.WriteString("</tool>")
	}
	b.WriteString("\n</available_tools>")
	return b.String()
}
