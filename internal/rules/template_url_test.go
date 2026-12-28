package rules

import "testing"

func TestRenderURLEscapesValues(t *testing.T) {
	ctx := map[string]any{
		"req": map[string]any{"params": map[string]any{"o": "a%23b"}, "rawquery": "id=eq.1&x=2"},
		"res": map[string]any{"ref": "refs/heads/feat#1", "id": "1&or=x", "up": "a/../b", "url": "https://h/p?q=1"},
	}
	for tpl, want := range map[string]string{
		"/r/{{req.params.o}}/git/{{res.ref}}": "/r/a%23b/git/refs/heads/feat%231",
		"/t?id=eq.{{res.id}}":                 "/t?id=eq.1%26or%3Dx",
		"/t?{{req.rawquery}}":                 "/t?id=eq.1&x=2",
		"{{res.url}}":                         "https://h/p?q=1",
	} {
		if got, err := RenderURL(tpl, ctx); err != nil || got != want {
			t.Errorf("%s: got %q %v, want %q", tpl, got, err, want)
		}
	}
	if _, err := RenderURL("/x/{{res.up}}", ctx); err == nil {
		t.Error("dot segments accepted")
	}
}

func TestParseRefusesFileWithoutRulesList(t *testing.T) {
	if _, err := Parse([]byte("- id: \"x\"\n  action: \"deny\"\n"), "r.yaml"); err == nil {
		t.Error("a bare list was silently ignored")
	}
	for _, ok := range []string{"", "# only comments\n", "rules:\n", "rules: []\n"} {
		if _, err := Parse([]byte(ok), "r.yaml"); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}
