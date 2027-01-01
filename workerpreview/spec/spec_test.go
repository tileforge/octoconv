package spec

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, raw := range []string{"", `{"enabled":false}`} {
		o, err := Parse([]byte(raw))
		if err != nil || o.Enabled || len(o.Variants()) != 0 {
			t.Fatal(raw)
		}
	}
	o, err := Parse([]byte(`{"enabled":true}`))
	if err != nil || len(o.Variants()) != 3 || o.Format != "webp" || o.Sizes[0] != 128 || o.Sizes[1] != 512 || o.Sizes[2] != 1280 {
		t.Fatal(o, err)
	}
	o, err = Parse([]byte(`{"enabled":true,"sizes":[640,128],"format":"png","animated":true}`))
	v := o.Variants()
	if err != nil || len(v) != 3 || v[0].Role != "thumbnail" || v[1].Size != 640 || v[1].Format != "png" || v[2].Format != "webp" || !v[2].Animated {
		t.Fatal(v, err)
	}
	for _, raw := range []string{`{}`, `null`, `{"enabled":1}`, `{"enabled":true}{}`, `{"enabled":true,"Enabled":true}`,
		`{"enabled":true,"sizes":[]}`, `{"enabled":true,"sizes":[63]}`, `{"enabled":true,"sizes":[1281]}`,
		`{"enabled":true,"sizes":[64,128,256,512]}`, `{"enabled":true,"sizes":[128,128]}`,
		`{"enabled":true,"enabled":false}`, `{"enabled":true,"animated":null}`, `{"enabled":true,"format":"jpeg"}`, strings.Repeat(" ", 1025)} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
