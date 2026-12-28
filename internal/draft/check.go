package draft

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Proposal is what the model says about one operation. It decides nothing by itself.
type Proposal struct {
	Operation  string `json:"operation"`
	Reversible bool   `json:"reversible"`
	Why        string `json:"why"`
	Before     string `json:"before_image"`
	Method     string `json:"inverse_method"`
	URL        string `json:"inverse_url"`
	Body       string `json:"inverse_body"`
	Tool       string `json:"inverse_tool"`
	Args       string `json:"inverse_args"`
}

var (
	expression = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
	allowed    = regexp.MustCompile(`^(req\.params|req\.body|res\.body|before\.body)(\[0\])?(\.[A-Za-z_]\w*(\[0\])?)*$`)
	literal    = regexp.MustCompile(`^[\w.~-]*$`)
	param      = regexp.MustCompile(`^\{(\w+)\}$`)
)

// expressions checks every {{...}} of a template and returns them.
func expressions(tpl string, roots ...string) ([]string, error) {
	var out []string
	for _, m := range expression.FindAllStringSubmatch(tpl, -1) {
		e := m[1]
		if !allowed.MatchString(e) || !slices.ContainsFunc(roots, func(r string) bool { return strings.HasPrefix(e, r) }) {
			return nil, fmt.Errorf("expression %q is not allowed here", text(e, 60))
		}
		out = append(out, e)
	}
	return out, nil
}

// literals returns the fixed segments of a spec path.
func literals(path string) []string {
	var out []string
	for _, s := range strings.Split(strings.Trim(path, "/"), "/") {
		if !strings.Contains(s, "{") {
			out = append(out, s)
		}
	}
	return out
}

func params(path string) map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Split(path, "/") {
		if p := param.FindStringSubmatch(s); p != nil {
			m[p[1]] = true
		}
	}
	return m
}

var anyBrace = regexp.MustCompile(`\{\{[^{}]*\}\}|\{\w+\}`)

// normalize writes a spec-style {name} as a template, but only for a parameter of the
// original call, where it can mean nothing else.
func normalize(tpl string, orig Operation) string {
	own := params(orig.Path)
	return anyBrace.ReplaceAllStringFunc(tpl, func(s string) string {
		if name := strings.Trim(s, "{}"); !strings.HasPrefix(s, "{{") && own[name] {
			return "{{req.params." + name + "}}"
		}
		return s
	})
}

// checkURL accepts a relative URL only if it calls a documented endpoint of the same service,
// inside the same scope (owner, repository, project...) as the original call.
func checkURL(tpl, method string, orig Operation, ops []Operation, roots ...string) (Operation, error) {
	none := Operation{}
	if !strings.HasPrefix(tpl, "/") || strings.HasPrefix(tpl, "//") {
		return none, errors.New("the URL must be a path of the same service")
	}
	exprs, err := expressions(tpl, roots...)
	if err != nil {
		return none, err
	}
	for _, e := range exprs {
		if name, ok := strings.CutPrefix(e, "req.params."); ok && !params(orig.Path)[name] {
			return none, fmt.Errorf("the original call has no parameter %q", name)
		}
	}
	bare := expression.ReplaceAllString(tpl, "\x01")
	if strings.ContainsAny(bare, "{}\\# @%") || strings.Contains(bare, "..") || strings.Contains(bare, "://") {
		return none, errors.New("the URL contains characters that are not allowed")
	}
	path, query, _ := strings.Cut(bare, "?")
	if query != "" {
		for _, kv := range strings.Split(query, "&") {
			k, v, _ := strings.Cut(kv, "=")
			if !literal.MatchString(k) || v != "\x01" && !literal.MatchString(v) {
				return none, errors.New("the query of the URL is not allowed")
			}
		}
	}
	pathTpl, _, _ := strings.Cut(tpl, "?")
	segs := strings.Split(pathTpl, "/")
	got := strings.Split(path, "/")
	if len(segs) != len(got) {
		return none, errors.New("unsupported URL template")
	}
	// Parameters before the last fixed segment of the original path say where it acts.
	scope := map[string]bool{}
	var pending []string
	for _, s := range strings.Split(orig.Path, "/") {
		if p := param.FindStringSubmatch(s); p != nil {
			pending = append(pending, p[1])
		} else {
			for _, n := range pending {
				scope[n] = true
			}
			pending = nil
		}
	}
next:
	for _, op := range ops {
		want := strings.Split(op.Path, "/")
		if op.Method != method || len(want) != len(got) {
			continue
		}
		for i, w := range want {
			p := param.FindStringSubmatch(w)
			switch {
			case p == nil && got[i] != w:
				continue next
			case p != nil && got[i] != "\x01": // no fixed value in place of a parameter
				continue next
			case p != nil && scope[p[1]]:
				if m := expression.FindStringSubmatch(segs[i]); m == nil || m[1] != "req.params."+p[1] {
					continue next
				}
			}
		}
		// Every fixed part of the scope must be there too.
		for n := range scope {
			if !slices.Contains(exprs, "req.params."+n) {
				continue next
			}
		}
		return op, nil
	}
	return none, fmt.Errorf("%s %s is not a documented call in the same scope", method, text(tpl, 100))
}

var writes = []string{"POST", "PUT", "PATCH", "DELETE"}

// checkHTTP says why a proposal must be refused.
func checkHTTP(p Proposal, orig Operation, ops []Operation) error {
	if !slices.Contains(writes, p.Method) {
		return errors.New("the inverse must be a POST, PUT, PATCH or DELETE")
	}
	roots := []string{"req.params", "req.body", "res.body"}
	if p.Before != "" {
		if _, err := checkURL(p.Before, "GET", orig, ops, "req.params", "req.body"); err != nil {
			return fmt.Errorf("state read: %w", err)
		}
		roots = append(roots, "before.body")
	}
	target, err := checkURL(p.URL, p.Method, orig, ops, roots...)
	if err != nil {
		return fmt.Errorf("inverse: %w", err)
	}
	if l := literals(orig.Path); len(l) > 0 && !slices.Contains(literals(target.Path), l[len(l)-1]) {
		return errors.New("the inverse acts on another kind of resource")
	}
	// A DELETE undoes only a creation: after a change it would destroy what was there before.
	if p.Method == "DELETE" && !(orig.Method == "PUT" && target.Path == orig.Path) {
		last := p.URL[strings.LastIndex(p.URL, "/")+1:]
		m := expression.FindStringSubmatch(last)
		if orig.Method != "POST" || m == nil || strings.HasPrefix(m[1], "req.params.") {
			return errors.New("the DELETE does not remove only what the call created")
		}
	}
	if p.Body != "" {
		if _, err := expressions(p.Body, roots...); err != nil {
			return fmt.Errorf("inverse body: %w", err)
		}
		whole := expression.FindString(p.Body) == strings.TrimSpace(p.Body)
		bare := expression.ReplaceAllString(p.Body, "0")
		if strings.Contains(bare, "{{") || !whole && !json.Valid([]byte(bare)) {
			return errors.New("the inverse body is not a valid template")
		}
	}
	return nil
}

var quotedExpr = regexp.MustCompile(`"\{\{[^{}"]*\}\}"|\{\{[^{}"]*\}\}`)

// checkTool: the inverse tool must exist, be related by name, and take only values of the call.
func checkTool(p Proposal, orig Tool, tools []Tool) error {
	words := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r == '_' || r == '-' || r == '.' })
	}
	if !slices.ContainsFunc(tools, func(t Tool) bool { return t.Name == p.Tool }) {
		return errors.New("the inverse tool does not exist on this server")
	}
	ow := words(orig.Name)
	if !slices.ContainsFunc(words(p.Tool), func(w string) bool { return slices.Contains(ow, w) }) {
		return errors.New("the inverse tool is not related to the original one")
	}
	if _, err := expressions(p.Args, "req.body", "res.body"); err != nil {
		return err
	}
	var args map[string]any
	if json.Unmarshal([]byte(quotedExpr.ReplaceAllString(p.Args, `"\u0001"`)), &args) != nil || len(args) == 0 {
		return errors.New("the arguments are not a valid template")
	}
	for _, v := range args {
		if v != "\x01" {
			return errors.New("every argument must come from the call or its result")
		}
	}
	return nil
}
