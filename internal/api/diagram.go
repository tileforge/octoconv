package api

import (
	"bytes"
	"regexp"

	"github.com/tileforge/octoconv/internal/convert"
)

// DOT treats comments as whitespace between tokens.
const dotSeparator = `(?:\s|(?://|#)[^\n]*\n|/\*.*?\*/)`

// Gate the declared text format here. Syntax validation belongs to the
// isolated worker. Leading Mermaid and Graphviz comments are optional.
var diagramStart = map[string]*regexp.Regexp{
	"mmd":  regexp.MustCompile(`(?i)^(?:%%[^\n]*\n\s*)*(?:graph|flowchart|sequenceDiagram|classDiagram(?:-v2)?|stateDiagram(?:-v2)?|erDiagram|gantt|journey|pie|timeline|mindmap|gitGraph:?|zenuml|quadrantChart|xychart(?:-beta)?|(?:sankey|block|packet|architecture|radar|treemap)(?:-beta)?|kanban|requirementDiagram|C4\w+)(?:\s|;|$)`),
	"puml": regexp.MustCompile(`(?i)^@startuml\s`),
	"dot":  regexp.MustCompile(`(?is)^` + dotSeparator + `*(?:strict` + dotSeparator + `+)?(?:di)?graph(?:[\s{"<]|//|/\*)`),
}

func diagramText(source string, prefix []byte) bool {
	match := diagramStart[source]
	if match == nil || !convert.LooksLikeTextFromPrefix(prefix) {
		return false
	}
	body := bytes.TrimSpace(bytes.TrimPrefix(prefix, []byte{0xef, 0xbb, 0xbf}))
	return match.Match(body)
}
