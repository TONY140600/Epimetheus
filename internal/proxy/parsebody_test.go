package proxy

import (
	"testing"

	"github.com/tony140600/epimetheus/internal/rules"
)

func TestParseBodyJSONSentAsForm(t *testing.T) {
	const form = "application/x-www-form-urlencoded"
	cases := []struct{ body, path, want string }{
		{`{"labels":["bug"]}`, "b.labels[0]", "bug"},
		{` {"title":"a&b=c"} `, "b.title", "a&b=c"},
		{`To=%2B39000&Body=hi`, "b.Body", "hi"},
		{`{broken=1`, "b.{broken", "1"},
	}
	for _, c := range cases {
		got, ok := rules.Lookup(map[string]any{"b": parseBody(form, []byte(c.body))}, c.path)
		if !ok || got != c.want {
			t.Errorf("parseBody(%q) %s = %v, %v; want %q", c.body, c.path, got, ok, c.want)
		}
	}
}
