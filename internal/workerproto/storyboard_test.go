package workerproto

import (
	"os"
	"strings"
	"testing"
)

func TestStoryboardContract(t *testing.T) {
	data, err := os.ReadFile("../../cmd/standalone/manifests/manifest-av-storyboard.json")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.formats) != 15 || parsed.version != 1 {
		t.Fatal("unexpected format contract")
	}
	for _, tc := range [][2]string{
		{StoryboardCapability, "octoconv.convert.av"}, {`"mp4"`, `"mp3"`}, {`"png"`, `"jpg"`}, {`"version": 1`, `"version": 2`},
	} {
		if _, err := parseManifest([]byte(strings.Replace(string(data), tc[0], tc[1], 1))); err == nil {
			t.Errorf("accepted %s", tc[1])
		}
	}
}
