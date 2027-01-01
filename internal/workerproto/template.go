package workerproto

import (
	"github.com/tileforge/octoconv/internal/convert"
	"path"
)

const (
	TemplateCapability = "octoconv.template.document"
	TemplateOperation  = "template"
	MaxTemplateImages  = 12
	MaxTemplateData    = 2 << 20
	MaxTemplateImage   = 8 << 20
)

func TemplatePair(source, target string) bool {
	return source == "docx" && (target == "docx" || target == "pdf")
}
func (m Match) MatchesTemplate() bool {
	native := m.ClientOperation == TemplateOperation && m.LegacyOperation == TemplateOperation
	return native && m.CapabilityID == TemplateCapability && m.CapabilityVersion == 1 && m.LegacyEngine == convert.EngineDocument
}

// The approved port, not a client-supplied role, determines each input.
func (p OrderedInputs) FormatAt(index int, name string) string {
	if !p.template || index == 0 {
		return p.Format
	}
	if index == 1 {
		return "json"
	}
	format := convert.NormalizeFormat(path.Ext(name))
	if format == "png" || format == "jpg" {
		return format
	}
	return ""
}
func templateExtensions(sources []storedJobInput) map[string]any {
	names := []string{}
	for _, s := range sources[2:] {
		names = append(names, s.Filename)
	}
	return map[string]any{"template": map[string]any{"images": names}}
}
