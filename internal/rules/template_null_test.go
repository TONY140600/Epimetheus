package rules

import "testing"

func TestRenderBodyKeepsNullFields(t *testing.T) {
	ctx := map[string]any{"before": map[string]any{"body": map[string]any{"due_on": nil, "milestone": nil, "title": "v1"}}}
	got, err := RenderBody(`{"due_on":"{{before.body.due_on}}","m":{{before.body.milestone.number}},"title":"{{before.body.title}}"}`, nil, ctx)
	if want := `{"due_on":null,"m":null,"title":"v1"}`; err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{`{"a":"x {{before.body.due_on}}"}`, `{"a":"{{before.body.absent}}"}`} {
		if _, err := RenderBody(bad, nil, ctx); err == nil {
			t.Errorf("%s: expected an error", bad)
		}
	}
}
