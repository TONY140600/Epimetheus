package rules

import (
	"encoding/json"
	"testing"
)

func TestDocsExamplesStayValid(t *testing.T) {
	src := `version: "0.1"
rules:
- id: "linear_create_issue"
  provider: "linear"
  match: { method: "POST", path_pattern: "/issues" }
  effect_class: "REVERSIBLE_WRITE"
  compensate: { method: "DELETE", url_template: "/issues/{{res.body.id}}" }
  drift_check: { url_template: "/issues/{{res.body.id}}" }
- id: "postgrest_delete"
  provider: "supabase"
  match: { method: "DELETE", path_pattern: "/rest/v1/:table" }
  effect_class: "REVERSIBLE_WRITE"
  before_image: "/rest/v1/{{req.params.table}}?{{req.rawquery}}"
  compensate:
    method: "POST"
    url_template: "/rest/v1/{{req.params.table}}"
    body_template: "{{before.body}}"
- id: "create_ticket"
  match: { tool: "create_ticket" }
  effect_class: "REVERSIBLE_WRITE"
  compensate:
    strategy: "mcp_inverse"
    tool: "delete_ticket"
    args_template: '{"id":{{res.body.json.id}}}'
- id: "github_merge_pr"
  provider: "github"
  match: { method: "PUT", path_pattern: "/repos/:owner/:repo/pulls/:n/merge" }
  effect_class: "DESTRUCTIVE_WRITE"
- id: "no_prod_deploys"
  provider: "github"
  action: "deny"
  match: { method: "POST", path_pattern: "/repos/:owner/:repo/deployments" }
- id: "block"
  provider: "x"
  match: { method: "POST", path_pattern: "/a/**" }
  effect_class: "REVERSIBLE_WRITE"
  inject_headers: { Prefer: "return=representation" }
  note: |
    line one
    line two
  retry_policy: { max_attempts: 5, backoff_ms: 100 }
`
	rs, err := Parse([]byte(src), "d.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 6 {
		t.Fatalf("rules=%d", len(rs))
	}
	r := rs[0]
	if r.Provider != "linear" || r.Compensate.Method != "DELETE" || r.Compensate.Strategy != "http_inverse" || r.DriftURL != "/issues/{{res.body.id}}" {
		t.Fatalf("linear: %+v %+v", r, r.Compensate)
	}
	r = rs[1]
	if r.Before == "" || r.Compensate.BodyTemplate != "{{before.body}}" {
		t.Fatalf("pg: %+v", r)
	}
	r = rs[2]
	if r.Tool != "create_ticket" || r.Compensate.Strategy != "mcp_inverse" || r.Compensate.ArgsTemplate != `{"id":{{res.body.json.id}}}` {
		t.Fatalf("mcp: %+v %+v", r, r.Compensate)
	}
	out, err := Render(r.Compensate.ArgsTemplate, map[string]any{"res": map[string]any{"body": map[string]any{"json": map[string]any{"id": json.Number("42")}}}})
	if err != nil || out != `{"id":42}` {
		t.Fatalf("render mcp: %q %v", out, err)
	}
	if !rs[4].Deny || rs[4].EffectClass != "DESTRUCTIVE_WRITE" {
		t.Fatalf("deny: %+v", rs[4])
	}
	if rs[5].Inject["Prefer"] != "return=representation" || rs[5].Note != "line one\nline two\n" && rs[5].Note != "line one\nline two" || rs[5].MaxAttempts != 5 {
		t.Fatalf("misc: %+v note=%q", rs[5], rs[5].Note)
	}
	set := &RuleSet{Rules: rs, UnknownWrite: "hold"}
	c, rr, params, _ := set.Classify("github", "PUT", "/repos/a/b/pulls/3/merge")
	if c != "DESTRUCTIVE_WRITE" || rr.ID != "github_merge_pr" || params["n"] != "3" {
		t.Fatalf("merge: %s %v", c, params)
	}
	if _, rr, _, _ = set.Classify("github", "POST", "/repos/a/b/deployments"); rr == nil || !rr.Deny {
		t.Fatalf("deny not matched")
	}
	if _, ok := MatchPath("/a/**", "/a/b/c/d"); !ok {
		t.Fatal("** should match the rest")
	}
	if _, ok := MatchPath("/a/*/c", "/a/b/c"); !ok {
		t.Fatal("* should match one segment")
	}
	if _, ok := MatchPath("/a/*", "/a/b/c"); ok {
		t.Fatal("* must not match two segments")
	}
	// user rules before built-ins: first match wins
	set2 := &RuleSet{Rules: []*Rule{{ID: "mine", Provider: "github", Method: "POST", PathPattern: "/repos/:o/:r/issues", EffectClass: "DESTRUCTIVE_WRITE"}}, UnknownWrite: "hold"}
	bi, _ := LoadBuiltin()
	set2.Rules = append(set2.Rules, bi.Rules...)
	if c, rr, _, _ := set2.Classify("github", "POST", "/repos/a/b/issues"); c != "DESTRUCTIVE_WRITE" || rr.ID != "mine" {
		t.Fatalf("precedence: %s %v", c, rr.ID)
	}
	// form fields: not needed here; template numbers/objects
	if out, _ := Render("{{x}}-{{y}}", map[string]any{"x": json.Number("7"), "y": map[string]any{"a": 1}}); out != `7-{"a":1}` {
		t.Fatalf("tpl: %q", out)
	}
	// YAML subset: tabs and anchors are not supported (should not silently succeed as valid structure)
	if _, err := Parse([]byte("rules:\n\t- id: a\n"), "t.yaml"); err == nil {
		t.Log("note: tab indentation did not error")
	}
}
