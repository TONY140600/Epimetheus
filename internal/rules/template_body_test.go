package rules

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Values from the agent or the service must stay values in the inverse body.
func TestRenderBodyCannotBeInjected(t *testing.T) {
	evil := `x","destination":"/etc/passwd`
	ctx := map[string]any{"v": map[string]any{
		"s": evil, "n": json.Number("7"), "num": "12", "bad": `1,"admin":true`,
		"obj": map[string]any{"a": `"`}, "nl": "a\nb\\", "f": "a&admin=1",
	}}
	for tpl, want := range map[string]any{
		`{"source":"{{v.s}}"}`:            map[string]any{"source": evil},
		`{"t":"pre {{v.nl}} post"}`:       map[string]any{"t": "pre a\nb\\ post"},
		`{"id":{{v.n}}}`:                  map[string]any{"id": float64(7)},
		`{"id":{{v.num}}}`:                map[string]any{"id": float64(12)},
		`{"id":{{v.bad}}}`:                map[string]any{"id": `1,"admin":true`},
		`{"o":{{v.obj}},"k":"\"{{v.n}}"}`: map[string]any{"o": map[string]any{"a": `"`}, "k": `"7`},
		`{{v.obj}}`:                       map[string]any{"a": `"`},
	} {
		out, err := RenderBody(tpl, nil, ctx)
		var got any
		if err != nil || json.Unmarshal([]byte(out), &got) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q %v", tpl, out, err)
		}
	}
	form := map[string]string{"content-type": "application/x-www-form-urlencoded"}
	if out, err := RenderBody("name={{v.f}}", form, ctx); err != nil || out != "name=a%26admin%3D1" {
		t.Errorf("form: %q %v", out, err)
	}
}
