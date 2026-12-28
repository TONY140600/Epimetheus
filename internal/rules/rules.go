// Package rules implements the Compensation Rule DSL, the effect classifier
// and the template engine used to derive inverse actions.
package rules

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed builtin/*.yaml
var builtinFS embed.FS

// Rule describes how to classify a call and how to undo it.
type Rule struct {
	ID          string
	Provider    string
	Method      string // "" or "*" = any
	PathPattern string
	Tool        string // MCP tool name (provider "mcp")
	EffectClass string
	Kind        string // "llm" marks LLM calls (model/prompt overrides, token accounting)
	Compensate  *Compensate
	Before      string // url_template of a GET executed *before* the write (before-image)
	DriftURL    string // url_template of a GET whose ETag must still match at rollback
	MaxAttempts int
	BackoffMS   int
	MaxAgeSec   int
	Inject      map[string]string // headers injected on the upstream request
	Note        string
	Deny        bool // action: deny -> blocked outright in guarded mode
	// RequireApproval holds the call in guarded mode although an inverse is stored,
	// for inverses that may fail.
	RequireApproval bool
	Builtin         bool `json:"-"` // shipped with Epimetheus: on unless switched off
}

// Compensate is the inverse action.
type Compensate struct {
	Strategy     string // http_inverse | mcp_inverse | none
	Method       string
	URLTemplate  string
	BodyTemplate string
	// OnlyRequestFields keeps in the inverse body only the fields the request changed, so that
	// untouched columns (such as GENERATED ALWAYS ids) are not written back.
	OnlyRequestFields bool
	Tool              string
	ArgsTemplate      string
	Headers           map[string]string
}

// RuleSet is an ordered rule list (first match wins) plus global policy.
type RuleSet struct {
	Rules        []*Rule
	UnknownWrite string // hold | allow
}

func str(m map[string]any, k string) string {
	if v, ok := m[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}
func num(m map[string]any, k string) int {
	switch v := m[k].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func emptyValue(v any) bool {
	s := fmt.Sprint(v)
	return v == nil || s == "" || s == "map[]" || s == "[]"
}

// Parse parses a rule document (YAML subset or JSON).
func Parse(src []byte, name string) ([]*Rule, error) {
	var doc any
	var err error
	if strings.HasSuffix(name, ".json") {
		err = json.Unmarshal(src, &doc)
	} else {
		doc, err = parseYAML(string(src))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	root := asMap(doc)
	provider := str(root, "provider")
	list, isList := root["rules"].([]any)
	// A file whose rules are silently skipped would drop deny rules too.
	_, has := root["rules"]
	docMap, isMap := doc.(map[string]any) // asMap would turn a bare list into an empty map
	empty := doc == nil || (isMap && len(docMap) == 0)
	if !empty && !isList && !(has && emptyValue(root["rules"])) {
		return nil, fmt.Errorf("%s: no \"rules:\" list found", name)
	}
	var out []*Rule
	for n, it := range list {
		m := asMap(it)
		match := asMap(m["match"])
		r := &Rule{
			ID: str(m, "id"), Provider: provider, Method: strings.ToUpper(str(match, "method")),
			PathPattern: str(match, "path_pattern"), Tool: str(match, "tool"),
			EffectClass: str(m, "effect_class"), Kind: str(m, "kind"), Note: str(m, "note"),
			Before: str(m, "before_image"), Deny: str(m, "action") == "deny",
		}
		if p := str(m, "provider"); p != "" {
			r.Provider = p
		}
		if r.ID == "" {
			return nil, fmt.Errorf("%s: rule #%d has no id", name, n+1)
		}
		if r.Deny && r.EffectClass == "" {
			r.EffectClass = "DESTRUCTIVE_WRITE"
		}
		switch r.EffectClass {
		case "READ_ONLY", "REVERSIBLE_WRITE", "DESTRUCTIVE_WRITE", "IRREVERSIBLE":
		default:
			return nil, fmt.Errorf("%s: rule %s: invalid effect_class %q", name, r.ID, r.EffectClass)
		}
		r.RequireApproval = fmt.Sprint(m["require_approval"]) == "true"
		if c := asMap(m["compensate"]); len(c) > 0 {
			r.Compensate = &Compensate{
				Strategy: str(c, "strategy"), Method: strings.ToUpper(str(c, "method")),
				URLTemplate: str(c, "url_template"), BodyTemplate: str(c, "body_template"),
				Tool: str(c, "tool"), ArgsTemplate: str(c, "args_template"),
				Headers: map[string]string{},
			}
			r.Compensate.OnlyRequestFields = fmt.Sprint(c["only_request_fields"]) == "true"
			for k, v := range asMap(c["headers"]) {
				r.Compensate.Headers[k] = fmt.Sprint(v)
			}
			if r.Compensate.Strategy == "" {
				r.Compensate.Strategy = "http_inverse"
			}
		}
		rp := asMap(m["retry_policy"])
		r.MaxAttempts, r.BackoffMS = num(rp, "max_attempts"), num(rp, "backoff_ms")
		pre := asMap(m["preconditions"])
		r.MaxAgeSec = num(pre, "max_age_seconds")
		r.DriftURL = str(asMap(m["drift_check"]), "url_template")
		r.Inject = map[string]string{}
		for k, v := range asMap(m["inject_headers"]) {
			r.Inject[k] = fmt.Sprint(v)
		}
		out = append(out, r)
	}
	return out, nil
}

// LoadBuiltin loads the embedded provider rules (GitHub, PostgREST, LLMs, outbound mail).
func LoadBuiltin() (*RuleSet, error) {
	rs := &RuleSet{UnknownWrite: "hold"}
	ents, _ := builtinFS.ReadDir("builtin")
	for _, e := range ents {
		b, _ := builtinFS.ReadFile("builtin/" + e.Name())
		r, err := Parse(b, e.Name())
		if err != nil {
			return nil, err
		}
		for _, x := range r {
			x.Builtin = true
		}
		rs.Rules = append(rs.Rules, r...)
	}
	return rs, nil
}

// Load loads user rules from a file or directory (they take precedence over
// built-ins) and appends the built-in rules.
func Load(path string) (*RuleSet, error) {
	rs := &RuleSet{UnknownWrite: "hold"}
	if path != "" {
		var files []string
		st, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if st.IsDir() {
			for _, ext := range []string{"*.yaml", "*.yml", "*.json"} {
				m, _ := filepath.Glob(filepath.Join(path, ext))
				files = append(files, m...)
			}
			sort.Strings(files)
		} else {
			files = []string{path}
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			r, err := Parse(b, f)
			if err != nil {
				return nil, err
			}
			rs.Rules = append(rs.Rules, r...)
		}
	}
	bi, err := LoadBuiltin()
	if err != nil {
		return nil, err
	}
	rs.Rules = append(rs.Rules, bi.Rules...)
	return rs, nil
}

// MatchPath matches /a/:x/b/* style patterns and returns captured params.
func MatchPath(pattern, path string) (map[string]string, bool) {
	ps := strings.Split(strings.Trim(pattern, "/"), "/")
	xs := strings.Split(strings.Trim(path, "/"), "/")
	params := map[string]string{}
	for i, p := range ps {
		if p == "**" {
			return params, true
		}
		if i >= len(xs) {
			return nil, false
		}
		switch {
		case strings.HasPrefix(p, ":"):
			params[p[1:]] = xs[i]
		case p == "*":
		case p != xs[i] && p != unescaped(xs[i]):
			return nil, false
		}
	}
	return params, len(ps) == len(xs)
}

// unescaped lets a literal such as "My Docs" match the encoded segment.
func unescaped(seg string) string {
	if d, err := url.PathUnescape(seg); err == nil {
		return d
	}
	return seg
}

// Find returns the first rule matching an HTTP call.
func (rs *RuleSet) Find(provider, method, path string) (*Rule, map[string]string) {
	for _, r := range rs.Rules {
		if r.Tool != "" || (r.Provider != "" && r.Provider != provider) {
			continue
		}
		if r.Method != "" && r.Method != "*" && r.Method != method {
			continue
		}
		if params, ok := MatchPath(r.PathPattern, path); ok {
			return r, params
		}
	}
	return nil, nil
}

// FindTool returns the first rule matching an MCP tool call.
func (rs *RuleSet) FindTool(tool string) *Rule {
	for _, r := range rs.Rules {
		if r.Tool != "" && (r.Tool == tool || r.Tool == "*") {
			return r
		}
	}
	return nil
}

// Classify returns the effect class of an HTTP call and the rule that decided it.
func (rs *RuleSet) Classify(provider, method, path string) (class string, r *Rule, params map[string]string, reason string) {
	if r, params = rs.Find(provider, method, path); r != nil {
		return r.EffectClass, r, params, "rule:" + r.ID
	}
	switch method {
	case "GET", "HEAD", "OPTIONS":
		return "READ_ONLY", nil, nil, "default:safe-method"
	case "DELETE":
		return "DESTRUCTIVE_WRITE", nil, nil, "default:delete"
	}
	if rs.UnknownWrite == "allow" {
		return "REVERSIBLE_WRITE", nil, nil, "default:unknown-write-allowed"
	}
	return "DESTRUCTIVE_WRITE", nil, nil, "default:no-compensation-rule"
}
