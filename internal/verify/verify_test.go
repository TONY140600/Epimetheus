package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tony140600/epimetheus/internal/rules"
)

func TestRun(t *testing.T) {
	items := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Items are also created under a parent, at /issues/1/notes.
		id := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/issues/1"), "/notes"), "/")
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch {
		case r.Method == "POST":
			id = "n1"
			items[id] = map[string]any{"id": id}
		case items[id] == nil:
			w.WriteHeader(404)
			return
		case r.Method == "DELETE":
			delete(items, id)
			return
		}
		for k, v := range in {
			items[id][k] = v
		}
		_ = json.NewEncoder(w).Encode(items[id])
	}))
	defer srv.Close()
	rule := func(body string) *rules.Rule {
		return &rules.Rule{ID: "up", Provider: "n", Method: "PATCH", PathPattern: "/notes/:id", EffectClass: "REVERSIBLE_WRITE",
			Before:     "/notes/{{req.params.id}}",
			Compensate: &rules.Compensate{Strategy: "http_inverse", Method: "PATCH", URLTemplate: "/notes/{{req.params.id}}", BodyTemplate: body}}
	}
	test := Test{Service: "n", BaseURL: srv.URL, Create: "/notes", CreateIn: `{"title":"a","due":null}`,
		Action: "/notes/{{created.id}}", Body: `{"title":"b","due":"x"}`}
	quiet := func(string, ...any) {}

	test.Rule = rule(`{"title":"{{before.body.title}}","due":"{{before.body.due}}"}`)
	if err := Run(context.Background(), test, quiet); err != nil {
		t.Fatalf("good rule: %v", err)
	}
	test.Rule = rule(`{"title":"{{before.body.title}}"}`) // forgets a field
	if err := Run(context.Background(), test, quiet); err == nil || !strings.Contains(err.Error(), "due:") {
		t.Fatalf("wrong rule must fail: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("test data left behind: %v", items)
	}
	other := test
	other.Rule, other.Create = rule(`{"title":"{{before.body.title}}","due":"{{before.body.due}}"}`), "/issues/1/notes"
	if err := Run(context.Background(), other, quiet); err != nil || len(items) != 0 {
		t.Fatalf("created at another address: %v %v", err, items)
	}
	test.Action = "/notes/real-one"
	if err := Run(context.Background(), test, quiet); err == nil {
		t.Fatal("existing data must not be touched")
	}
}
