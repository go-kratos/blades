package activator

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"
)

const DefaultSystemInstruction = `Not all tools are loaded by default. Use activate_tools to enable relevant toolkits from <available_tools> before calling their tools.

Follow these rules:
1. Plan ahead: identify all toolkits needed for the current request and activate them together in a single activate_tools call with a concise reason.
2. Only activate toolkits relevant to the user's request.
3. Once activated, the toolkit's tools become callable in the next turn; do not re-activate already active toolkits.`

func defaultSystemInstruction(toolName string) string {
	return strings.ReplaceAll(DefaultSystemInstruction, DefaultToolName, toolName)
}

var (
	xmlAttrReplacer = strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
	)
	xmlDelimiterReplacer = strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	)
	availableToolsTmpl = template.Must(template.New("available_tools").Funcs(template.FuncMap{
		"xmlAttr": xmlAttrReplacer.Replace,
		"xmlText": xmlDelimiterReplacer.Replace,
	}).Parse(`<available_tools description="{{xmlAttr .Description}}">
{{- range .Tools}}
  <tool identifier="{{xmlAttr .Identifier}}" name="{{xmlAttr .Name}}">{{xmlText .Description}}</tool>
{{- end}}
</available_tools>`))
)

type availableToolsData struct {
	Description string
	Tools       []availableToolData
}

type availableToolData struct {
	Identifier  string
	Name        string
	Description string
}

func FormatEntriesAsXML(entries []Entry) string {
	return FormatEntriesAsXMLWithTool(entries, DefaultToolName)
}

func FormatEntriesAsXMLWithTool(entries []Entry, toolName string) string {
	resolvedTool := strings.TrimSpace(toolName)
	if resolvedTool == "" {
		resolvedTool = DefaultToolName
	}
	doc := availableToolsData{
		Description: fmt.Sprintf(
			"These tools are available on demand but not yet active. Call %s to enable them when needed.",
			resolvedTool,
		),
		Tools: make([]availableToolData, 0, len(entries)),
	}
	for _, entry := range entries {
		if strings.TrimSpace(entry.ID) == "" {
			continue
		}
		name := entry.Name
		if strings.TrimSpace(name) == "" {
			name = entry.ID
		}
		doc.Tools = append(doc.Tools, availableToolData{
			Identifier:  entry.ID,
			Name:        name,
			Description: entry.Description,
		})
	}
	var buf bytes.Buffer
	if err := availableToolsTmpl.Execute(&buf, doc); err != nil {
		return ""
	}
	return buf.String()
}
