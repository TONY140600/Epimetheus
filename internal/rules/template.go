package rules

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Render substitutes {{ path.to[0].value }} expressions using ctx. Non-string
// values are JSON-encoded, so "{{before.body}}" inlines a raw JSON document.
func Render(tpl string, ctx map[string]any) (string, error) {
	return render(tpl, ctx, nil)
}

// RenderURL is Render for URL templates: values taken from bodies, headers and query
// values are escaped, so that "feat#1" cannot become "feat". "/" is kept (git refs).
// req.path, req.params and req.rawquery are already encoded. An expression that opens
// the template is a whole URL and is left as it is.
func RenderURL(tpl string, ctx map[string]any) (string, error) {
	return render(tpl, ctx, func(before, expr, val string) (string, error) {
		if before == "" || expr == "req.path" || expr == "req.rawquery" || strings.HasPrefix(expr, "req.params.") {
			return val, nil
		}
		if strings.Contains(before, "?") {
			return url.QueryEscape(val), nil
		}
		parts := strings.Split(val, "/")
		for i, p := range parts {
			if p == "." || p == ".." {
				return "", fmt.Errorf("template: %q is not safe inside a URL path", expr)
			}
			parts[i] = url.PathEscape(p)
		}
		return strings.Join(parts, "/"), nil
	})
}

func render(tpl string, ctx map[string]any, escape func(before, expr, val string) (string, error)) (string, error) {
	var sb strings.Builder
	for {
		i := strings.Index(tpl, "{{")
		if i < 0 {
			sb.WriteString(tpl)
			return sb.String(), nil
		}
		j := strings.Index(tpl[i:], "}}")
		if j < 0 {
			return "", fmt.Errorf("template: unterminated expression in %q", tpl)
		}
		sb.WriteString(tpl[:i])
		expr := strings.TrimSpace(tpl[i+2 : i+j])
		v, ok := Lookup(ctx, expr)
		if !ok {
			return "", fmt.Errorf("template: cannot resolve %q", expr)
		}
		var val string
		switch x := v.(type) {
		case string:
			val = x
		case json.Number:
			val = x.String()
		default:
			b, _ := json.Marshal(x)
			val = string(b)
		}
		if escape != nil {
			var err error
			if val, err = escape(sb.String(), expr, val); err != nil {
				return "", err
			}
		}
		sb.WriteString(val)
		tpl = tpl[i+j+2:]
	}
}

// Lookup resolves a dotted/indexed path such as res.body.items[0].id.
func Lookup(root any, path string) (any, bool) {
	cur := root
	for _, seg := range splitPath(path) {
		name, idxs := seg, []int(nil)
		if k := strings.Index(seg, "["); k >= 0 {
			name = seg[:k]
			for _, part := range strings.Split(seg[k:], "[") {
				part = strings.TrimSuffix(part, "]")
				if part == "" {
					continue
				}
				n, err := strconv.Atoi(part)
				if err != nil {
					return nil, false
				}
				idxs = append(idxs, n)
			}
		}
		if name != "" {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			if cur, ok = m[name]; !ok {
				// case-insensitive fallback (HTTP headers)
				found := false
				for k, v := range m {
					if strings.EqualFold(k, name) {
						cur, found = v, true
						break
					}
				}
				if !found {
					return nil, false
				}
			}
		}
		for _, n := range idxs {
			a, ok := cur.([]any)
			if !ok || n < 0 || n >= len(a) {
				return nil, false
			}
			cur = a[n]
		}
	}
	if cur == nil {
		return nil, false
	}
	return cur, true
}

func splitPath(p string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '[':
			depth++
		case ']':
			depth--
		case '.':
			if depth == 0 {
				out = append(out, p[start:i])
				start = i + 1
			}
		}
	}
	return append(out, p[start:])
}

// RenderBody is Render for the body or arguments of an inverse call. A value taken
// from a request or response is data: it cannot close a string, add a JSON member
// or add a form field.
//
// A JSON template ("{..." or "[...") is escaped and must yield valid JSON. A template
// for a form body (by its Content-Type header) is query-escaped. A template that is a
// single expression, such as "{{before.body}}", is inserted as it is.
func RenderBody(tpl string, headers map[string]string, ctx map[string]any) (string, error) {
	form := false
	for k, v := range headers {
		if strings.EqualFold(k, "Content-Type") && strings.Contains(strings.ToLower(v), "x-www-form-urlencoded") {
			form = true
		}
	}
	t := strings.TrimSpace(tpl)
	isJSON := !form && !strings.HasPrefix(t, "{{") && (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "["))
	var escape func(before, expr, val string) (string, error)
	switch {
	case isJSON:
		escape = func(before, _, val string) (string, error) {
			if insideString(before) {
				q := quoteJSON(val)
				return q[1 : len(q)-1], nil
			}
			// Outside quotes only one complete non-string JSON value, or a new string.
			var v any
			if json.Valid([]byte(val)) && json.Unmarshal([]byte(val), &v) == nil {
				if _, isString := v.(string); !isString {
					return val, nil
				}
			}
			return quoteJSON(val), nil
		}
	case form && !(strings.HasPrefix(t, "{{") && strings.Index(t, "}}") == len(t)-2):
		escape = func(_, _, val string) (string, error) { return url.QueryEscape(val), nil }
	}
	if isJSON {
		tpl = keepNulls(tpl, ctx)
	}
	out, err := render(tpl, ctx, escape)
	if err == nil && isJSON && !json.Valid([]byte(out)) {
		return "", fmt.Errorf("template: the result is not valid JSON")
	}
	return out, err
}

var beforeExpr = regexp.MustCompile(`"\{\{\s*before\.body\.[^{}"\s]+\s*\}\}"|\{\{\s*before\.body\.[^{}"\s]+\s*\}\}`)

// keepNulls writes null for a field that was empty (null) before the write, so that the
// inverse empties it again. A missing field, or a null inside a longer string, stays an error.
func keepNulls(tpl string, ctx map[string]any) string {
	var out strings.Builder
	last := 0
	for _, m := range beforeExpr.FindAllStringIndex(tpl, -1) {
		expr := strings.TrimSpace(strings.Trim(tpl[m[0]:m[1]], `"{}`))
		quoted := tpl[m[0]] == '"'
		if !isNull(ctx, expr) || !quoted && insideString(tpl[:m[0]]) {
			continue
		}
		out.WriteString(tpl[last:m[0]])
		out.WriteString("null")
		last = m[1]
	}
	return out.String() + tpl[last:]
}

// isNull reports whether path, or one of its parents, is present and null.
func isNull(root map[string]any, path string) bool {
	var cur any = root
	for _, seg := range splitPath(path) {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = m[seg]; !ok {
			return false
		}
		if cur == nil {
			return true
		}
	}
	return false
}

// insideString reports whether s ends inside a JSON string.
func insideString(s string) bool {
	in := false
	for i := 0; i < len(s); i++ {
		switch {
		case in && s[i] == '\\':
			i++
		case s[i] == '"':
			in = !in
		}
	}
	return in
}

func quoteJSON(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
