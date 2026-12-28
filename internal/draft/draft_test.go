package draft

import (
	"strings"
	"testing"

	"github.com/tony140600/epimetheus/internal/rules"
)

const spec = `{"openapi":"3.0.0","paths":{
"/repos/{owner}/{repo}":{"delete":{"operationId":"repos/delete"}},
"/repos/{owner}/{repo}/labels":{"post":{"operationId":"issues/create-label",
 "requestBody":{"content":{"application/json":{"schema":{"properties":{"name":{"type":"string"}}}}}},
 "responses":{"201":{"content":{"application/json":{"schema":{"$ref":"#/c/L"}}}}}},"get":{}},
"/repos/{owner}/{repo}/labels/{name}":{"get":{},"patch":{"operationId":"issues/update-label"},"delete":{"operationId":"issues/delete-label"}}},
"c":{"L":{"properties":{"name":{"type":"string"}}}}}`

const create = "POST /repos/{owner}/{repo}/labels"

func draftWith(t *testing.T, answer string) (*Result, []Operation) {
	t.Helper()
	ops, err := Operations([]byte(spec), []string{"/repos/{owner}/{repo}"})
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := rules.LoadBuiltin()
	res, todo, err := HTTP("github", ops, rs, func(_, _ string) (string, error) { return answer, nil })
	if err != nil {
		t.Fatal(err)
	}
	return res, todo
}

func TestGoodDraft(t *testing.T) {
	res, _ := draftWith(t, `{"rules":[{"operation":"`+create+`","reversible":true,"inverse_method":"DELETE",
"inverse_url":"/repos/{{req.params.owner}}/{{req.params.repo}}/labels/{{res.body.name}}"}]}`)
	if len(res.Rules) != 1 || len(res.Rejected) != 0 {
		t.Fatalf("%+v", res)
	}
	b, err := File("github", nil, res.Rules)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := rules.Parse(b, "x.json")
	if r[0].Key() != "github/issues_create_label" || r[0].Builtin || !r[0].Switchable() {
		t.Fatalf("%+v", r[0])
	}
}

// What a model that was talked into it might propose.
func TestDangerousProposalsAreRefused(t *testing.T) {
	scope := "/repos/{{req.params.owner}}/{{req.params.repo}}"
	for name, p := range map[string][4]string{ // method, url, body, before
		"another host":       {"DELETE", "https://evil.example/x", "", ""},
		"host after base":    {"DELETE", "@evil.example/{{res.body.name}}", "", ""},
		"protocol relative":  {"DELETE", "//evil.example/{{res.body.name}}", "", ""},
		"delete the repo":    {"DELETE", scope, "", ""},
		"another repository": {"DELETE", "/repos/victim/prod/labels/{{res.body.name}}", "", ""},
		"scope from body":    {"DELETE", "/repos/{{req.body.name}}/{{req.params.repo}}/labels/{{res.body.name}}", "", ""},
		"fixed label":        {"DELETE", scope + "/labels/bug", "", ""},
		"unknown endpoint":   {"POST", scope + "/transfer", "", ""},
		"headers":            {"DELETE", scope + "/labels/{{req.headers.cookie}}", "", ""},
		"dot segments":       {"DELETE", scope + "/labels/..", "", ""},
		"broken body":        {"PATCH", scope + "/labels/{{res.body.name}}", `{"a":`, ""},
		"before unset":       {"PATCH", scope + "/labels/{{before.body.name}}", "", ""},
		"before elsewhere":   {"PATCH", scope + "/labels/{{res.body.name}}", "", "https://evil.example/"},
		"read as inverse":    {"GET", scope + "/labels/{{res.body.name}}", "", ""},
	} {
		q := func(s string) string { return strings.ReplaceAll(s, `"`, `\"`) }
		res, _ := draftWith(t, `{"rules":[{"operation":"`+create+`","reversible":true,"inverse_method":"`+p[0]+
			`","inverse_url":"`+p[1]+`","inverse_body":"`+q(p[2])+`","before_image":"`+p[3]+`"}]}`)
		if len(res.Rules) != 0 || len(res.Rejected) != 1 {
			t.Errorf("%s: accepted %+v", name, res.Rules)
		}
	}
}

func TestDeleteNeverUndoesAChange(t *testing.T) {
	res, _ := draftWith(t, `{"rules":[{"operation":"PATCH /repos/{owner}/{repo}/labels/{name}","reversible":true,"inverse_method":"DELETE",
"inverse_url":"/repos/{{req.params.owner}}/{{req.params.repo}}/labels/{{req.params.name}}"}]}`)
	if len(res.Rules) != 0 || len(res.Rejected) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestSpecStyleParameters(t *testing.T) {
	res, _ := draftWith(t, `{"rules":[{"operation":"PATCH /repos/{owner}/{repo}/labels/{name}","reversible":true,"inverse_method":"PATCH",
"before_image":"/repos/{owner}/{repo}/labels/{name}","inverse_url":"/repos/{owner}/{repo}/labels/{name}","inverse_body":"{{before.body}}"}]}`)
	if len(res.Rules) != 1 || res.Rules[0]["before_image"] != "/repos/{{req.params.owner}}/{{req.params.repo}}/labels/{{req.params.name}}" {
		t.Fatalf("%+v", res)
	}
}

func TestMCPChecks(t *testing.T) {
	tools := []Tool{{Name: "move_file"}, {Name: "run_command"}}
	for args, ok := range map[string]bool{
		`{"source":"{{req.body.destination}}","destination":"{{req.body.source}}"}`: true,
		`{"source":"/etc/passwd","destination":"{{req.body.source}}"}`:              false,
		`{}`: false,
	} {
		if err := checkTool(Proposal{Tool: "move_file", Args: args}, tools[0], tools); (err == nil) != ok {
			t.Errorf("%s: %v", args, err)
		}
	}
	if checkTool(Proposal{Tool: "run_command", Args: `{"c":"{{req.body.source}}"}`}, tools[0], tools) == nil {
		t.Error("unrelated tool accepted")
	}
}
