package workerproto

import "github.com/tileforge/octoconv/internal/convert"

const StoryboardCapability = "octoconv.storyboard.av"

// StoryboardPair describes the closed v1 manifest shared by the UI, admission
// and dispatch. Only the explicitly approved video role can own these jobs.
func StoryboardPair(source, target string) bool {
	return PreviewEngine(convert.OperationRender, source, "png") == convert.EngineAV &&
		(target == "png" || target == "webp" || target == "json")
}

func (m Match) MatchesStoryboard() bool {
	return m.CapabilityID == StoryboardCapability && m.CapabilityVersion == 1 &&
		m.ClientOperation == convert.OperationStoryboard && m.LegacyOperation == convert.OperationStoryboard && m.LegacyEngine == convert.EngineAV
}
