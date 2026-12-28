package rules

import "testing"

const specYAML = `version: "0.1"
provider: "github"
rules:
  - id: "github_add_label"
    match:
      method: "POST"
      path_pattern: "/repos/:owner/:repo/issues/:issue_number/labels"
    effect_class: "REVERSIBLE_WRITE"
    compensate:
      strategy: "http_inverse"
      method: "DELETE"
      url_template: "/repos/{{req.params.owner}}/{{req.params.repo}}/issues/{{req.params.issue_number}}/labels/{{req.body.labels[0]}}"
    retry_policy:
      max_attempts: 3
      backoff_ms: 500
    preconditions:
      max_age_seconds: 86400
`

func TestParseSpecDSL(t *testing.T) {
	rs, err := Parse([]byte(specYAML), "x.yaml")
	if err != nil || len(rs) != 1 {
		t.Fatalf("parse: %v %d", err, len(rs))
	}
	r := rs[0]
	if r.Provider != "github" || r.Method != "POST" || r.EffectClass != "REVERSIBLE_WRITE" || r.MaxAttempts != 3 || r.BackoffMS != 500 || r.MaxAgeSec != 86400 {
		t.Fatalf("bad rule: %+v", r)
	}
	if r.Compensate == nil || r.Compensate.Method != "DELETE" || r.Compensate.Strategy != "http_inverse" {
		t.Fatalf("bad compensate: %+v", r.Compensate)
	}
	params, ok := MatchPath(r.PathPattern, "/repos/acme/web/issues/7/labels")
	if !ok || params["owner"] != "acme" || params["issue_number"] != "7" {
		t.Fatalf("match: %v %v", params, ok)
	}
	out, err := Render(r.Compensate.URLTemplate, map[string]any{"req": map[string]any{
		"params": map[string]any{"owner": "acme", "repo": "web", "issue_number": "7"},
		"body":   map[string]any{"labels": []any{"bug"}}}})
	if err != nil || out != "/repos/acme/web/issues/7/labels/bug" {
		t.Fatalf("render: %q %v", out, err)
	}
}

func TestBuiltinLoadsAndClassifies(t *testing.T) {
	rs, err := LoadBuiltin()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ prov, m, p, want string }{
		{"github", "GET", "/repos/a/b", "READ_ONLY"},
		{"github", "POST", "/repos/a/b/issues", "REVERSIBLE_WRITE"},
		{"github", "DELETE", "/repos/a/b/git/refs/heads/x", "DESTRUCTIVE_WRITE"},
		{"openai", "POST", "/v1/chat/completions", "READ_ONLY"},
		{"sendgrid", "POST", "/v3/mail/send", "IRREVERSIBLE"},
		{"unknown", "POST", "/whatever", "DESTRUCTIVE_WRITE"}, // unknown write -> hold
		{"unknown", "DELETE", "/x", "DESTRUCTIVE_WRITE"},
	}
	for _, c := range cases {
		got, _, _, _ := rs.Classify(c.prov, c.m, c.p)
		if got != c.want {
			t.Errorf("%s %s %s: got %s want %s", c.prov, c.m, c.p, got, c.want)
		}
	}
	rs.UnknownWrite = "allow"
	if got, _, _, _ := rs.Classify("unknown", "POST", "/w"); got != "REVERSIBLE_WRITE" {
		t.Errorf("allow policy: %s", got)
	}
}

func TestTemplateMissingIsError(t *testing.T) {
	if _, err := Render("/x/{{res.body.id}}", map[string]any{"res": map[string]any{"body": map[string]any{}}}); err == nil {
		t.Fatal("expected error for unresolved expression")
	}
}
