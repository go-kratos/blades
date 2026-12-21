package activator

import (
	"html"
	"strings"
)

// DefaultSystemInstruction explains how on-demand toolkits in <available_tools>
// are discovered and activated via activate_tools.
const DefaultSystemInstruction = `Not all tools are loaded by default. Use activate_tools to enable relevant toolkits from <available_tools> before calling their tools.

Follow these rules:
1. Plan ahead: identify all toolkits needed for the current request and activate them together in a single activate_tools call with a concise reason.
2. Only activate toolkits relevant to the user's request.
3. Once activated, the toolkit's tools become callable in the next turn; do not re-activate already active toolkits.`

// FormatEntriesAsXML renders the compact <available_tools> discovery catalog.
func FormatEntriesAsXML(entries []Entry) string {
	var b strings.Builder
	b.WriteString(`<available_tools description="These tools are available on demand but not yet active. Call activate_tools to enable them when needed.">`)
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
