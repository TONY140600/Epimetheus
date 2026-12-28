// Package draft asks a language model for compensation rules and checks every one of them in
// code. The service description and the model's answer are both untrusted.
package draft

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Operation is one call of an HTTP API, reduced to what is needed to draft a rule.
type Operation struct {
	Method  string   `json:"method"`
	Path    string   `json:"path"` // as in the spec: /repos/{owner}/{repo}/labels
	ID      string   `json:"id,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Request []string `json:"request_fields,omitempty"`
	Returns []string `json:"response_fields,omitempty"`
}

// Key is how the model names an operation.
func (o Operation) Key() string { return o.Method + " " + o.Path }

var methods = []string{"get", "post", "put", "patch", "delete"}

// Operations reads an OpenAPI 3 document (JSON) and returns the calls under the path prefixes.
func Operations(spec []byte, prefixes []string) ([]Operation, error) {
	var doc map[string]any
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, errors.New("the OpenAPI specification must be JSON: " + err.Error())
	}
	paths, _ := doc["paths"].(map[string]any)
	if len(paths) == 0 {
		return nil, errors.New("no \"paths\" in the specification (OpenAPI 3 is expected)")
	}
	base := ""
	if servers, _ := doc["servers"].([]any); len(servers) > 0 {
		s, _ := servers[0].(map[string]any)
		if u, err := url.Parse(fmt.Sprint(s["url"])); err == nil {
			base = strings.TrimRight(u.Path, "/")
		}
	}
	var out []Operation
	for p, v := range paths {
		if !under(p, prefixes) {
			continue
		}
		item, _ := v.(map[string]any)
		for _, m := range methods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			o := Operation{Method: strings.ToUpper(m), Path: base + p, ID: text(op["operationId"], 80), Summary: text(op["summary"], 160)}
			body := dig(doc, deref(doc, op["requestBody"]), "content", "application/json", "schema")
			o.Request = fields(doc, body, "", 1)
			if res, _ := op["responses"].(map[string]any); res != nil {
				for _, code := range []string{"200", "201"} {
					if s := dig(doc, deref(doc, res[code]), "content", "application/json", "schema"); s != nil {
						o.Returns = fields(doc, s, "", 1)
						break
					}
				}
			}
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path+out[i].Method < out[j].Path+out[j].Method })
	return out, nil
}

func under(path string, prefixes []string) bool {
	for _, p := range prefixes {
		p = strings.TrimRight(p, "/")
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return len(prefixes) == 0
}

func deref(doc map[string]any, v any) map[string]any {
	m, _ := v.(map[string]any)
	for range 8 {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		var cur any = doc
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			c, _ := cur.(map[string]any)
			cur = c[strings.NewReplacer("~1", "/", "~0", "~").Replace(part)]
		}
		m, _ = cur.(map[string]any)
	}
	return m
}

func dig(doc map[string]any, m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		m = deref(doc, m[k])
	}
	return m
}

// fields lists "name:type" of an object schema, one level of nesting deep.
func fields(doc, schema map[string]any, prefix string, depth int) []string {
	if schema == nil {
		return nil
	}
	if schema["type"] == "array" {
		return fields(doc, deref(doc, schema["items"]), prefix+"[0].", depth)
	}
	var out []string
	all, _ := schema["allOf"].([]any)
	for _, s := range all {
		out = append(out, fields(doc, deref(doc, s), prefix, depth)...)
	}
	props, _ := schema["properties"].(map[string]any)
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := deref(doc, props[n])
		out = append(out, prefix+text(n, 60)+":"+text(p["type"], 20))
		if depth > 0 && p["type"] == "object" {
			out = append(out, fields(doc, p, prefix+n+".", depth-1)...)
		}
	}
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

var unprintable = regexp.MustCompile(`[\x00-\x1f\x7f-\x9f\x{200b}-\x{200f}\x{2028}-\x{202e}]+`)

// text makes a short single line of untrusted text.
func text(v any, max int) string {
	if v == nil {
		return ""
	}
	s := []rune(unprintable.ReplaceAllString(fmt.Sprint(v), " "))
	if len(s) > max {
		s = s[:max]
	}
	return string(s)
}
