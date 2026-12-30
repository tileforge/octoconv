package api

import (
	"bytes"
	"regexp"

	"github.com/tileforge/octoconv/internal/convert"
)

// Gate the declared text format here. Syntax validation belongs to the
// isolated worker. Leading Mermaid and Graphviz comments are optional.
var diagramStart = map[string]*regexp.Regexp{
	"mmd":  regexp.MustCompile(`(?i)^(?:%%[^\n]*\n\s*)*(?:graph|flowchart|sequenceDiagram|classDiagram(?:-v2)?|stateDiagram(?:-v2)?|erDiagram|gantt|journey|pie|timeline|mindmap|gitGraph|quadrantChart|xychart(?:-beta)?|sankey-beta|block-beta|packet-beta|architecture-beta|kanban|requirementDiagram|C4\w+|radar-beta|treemap-beta)(?:\s|;|$)`),
	"puml": regexp.MustCompile(`(?i)^@startuml\s`),
	"dot":  regexp.MustCompile(`(?is)^(?:(?:(?://|#)[^\n]*\n|/\*.*?\*/)\s*)*(?:strict\s+)?(?:di)?graph(?:\s|\{)`),
}

func diagramText(source string, prefix []byte) bool {
	match := diagramStart[source]
	if match == nil || !convert.LooksLikeTextFromPrefix(prefix) {
		return false
	}
	body := bytes.TrimSpace(bytes.TrimPrefix(prefix, []byte{0xef, 0xbb, 0xbf}))
	return match.Match(body)
}
