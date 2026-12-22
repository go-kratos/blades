package activator

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"

	"github.com/go-kratos/blades/plugin"
)

const DefaultSystemInstruction = `Not all plugins are loaded by default. Use activate_plugins to enable relevant plugins from the available_plugins catalog before calling their tools.

Follow these rules:
1. Plan ahead: identify all plugins needed for the current request and activate them together in a single activate_plugins call with a concise reason.
2. Only activate plugins relevant to the user's request.
3. Once activated, the plugin's tools become callable in the next turn; do not re-activate already active plugins.`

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
	availablePluginsTmpl = template.Must(template.New("available_plugins").Funcs(template.FuncMap{
		"xmlAttr": xmlAttrReplacer.Replace,
		"xmlText": xmlDelimiterReplacer.Replace,
	}).Parse(`<available_plugins description="{{xmlAttr .Description}}">
{{- range .Plugins}}
  <plugin identifier="{{xmlAttr .Identifier}}" name="{{xmlAttr .Name}}">{{xmlText .Description}}</plugin>
{{- end}}
</available_plugins>`))
)

type availablePluginsData struct {
	Description string
	Plugins     []availablePluginData
}

type availablePluginData struct {
	Identifier  string
	Name        string
	Description string
}

func FormatPluginsAsXML(plugins []plugin.Plugin) string {
	return FormatPluginsAsXMLWithTool(plugins, DefaultToolName)
}

func FormatPluginsAsXMLWithTool(plugins []plugin.Plugin, toolName string) string {
	resolvedTool := strings.TrimSpace(toolName)
	if resolvedTool == "" {
		resolvedTool = DefaultToolName
	}
	doc := availablePluginsData{
		Description: fmt.Sprintf(
			"These plugins are available on demand but not yet active. Call %s to enable them when needed.",
			resolvedTool,
		),
		Plugins: make([]availablePluginData, 0, len(plugins)),
	}
	for _, p := range plugins {
		if p == nil {
			continue
		}
		id := strings.TrimSpace(p.Name())
		if id == "" {
			continue
		}
		var desc string
		if d, ok := p.(plugin.Describer); ok {
			desc = d.Description()
		}
		doc.Plugins = append(doc.Plugins, availablePluginData{
			Identifier:  id,
			Name:        plugin.DisplayName(p),
			Description: desc,
		})
	}
	var buf bytes.Buffer
	if err := availablePluginsTmpl.Execute(&buf, doc); err != nil {
		return ""
	}
	return buf.String()
}
