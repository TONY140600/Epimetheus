package rules

import (
	"fmt"
	"strconv"
	"strings"
)

// A deliberately small YAML subset parser (block maps, block lists, scalars,
// flow lists, "|" block scalars, comments). Enough for the compensation DSL
// without any third-party dependency. Rules may also be written as .json.

type yline struct {
	indent int
	text   string
	raw    string
}

func parseYAML(src string) (any, error) {
	var ls []yline
	for _, raw := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		trim := strings.TrimLeft(raw, " ")
		if trim == "" || strings.HasPrefix(trim, "#") || trim == "---" {
			continue
		}
		if strings.Contains(raw, "\t") && strings.HasPrefix(raw, "\t") {
			return nil, fmt.Errorf("yaml: tabs are not allowed for indentation: %q", raw)
		}
		ls = append(ls, yline{indent: len(raw) - len(trim), text: strings.TrimRight(stripComment(trim), " "), raw: raw})
	}
	if len(ls) == 0 {
		return map[string]any{}, nil
	}
	i := 0
	v, err := parseBlock(ls, &i, ls[0].indent)
	if err != nil {
		return nil, err
	}
	if i < len(ls) {
		return nil, fmt.Errorf("yaml: unexpected content %q", ls[i].text)
	}
	return v, nil
}

func stripComment(s string) string {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case '#':
			if !inS && !inD && (i == 0 || s[i-1] == ' ') {
				return s[:i]
			}
		}
	}
	return s
}

func parseBlock(ls []yline, i *int, indent int) (any, error) {
	if strings.HasPrefix(ls[*i].text, "- ") || ls[*i].text == "-" {
		return parseList(ls, i, indent)
	}
	return parseMap(ls, i, indent)
}

func parseList(ls []yline, i *int, indent int) (any, error) {
	out := []any{}
	for *i < len(ls) && ls[*i].indent == indent && (strings.HasPrefix(ls[*i].text, "- ") || ls[*i].text == "-") {
		rest := strings.TrimLeft(strings.TrimPrefix(ls[*i].text, "-"), " ")
		if rest == "" {
			*i++
			if *i < len(ls) && ls[*i].indent > indent {
				v, err := parseBlock(ls, i, ls[*i].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			} else {
				out = append(out, nil)
			}
			continue
		}
		if k, _, ok := splitKV(rest); ok && !strings.HasPrefix(rest, "\"") && !strings.HasPrefix(rest, "[") && k != "" {
			off := indent + (len(ls[*i].text) - len(rest))
			ls[*i] = yline{indent: off, text: rest, raw: strings.Repeat(" ", off) + rest}
			v, err := parseMap(ls, i, off)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		out = append(out, scalar(rest))
		*i++
	}
	return out, nil
}

func splitKV(s string) (string, string, bool) {
	if strings.HasPrefix(s, "\"") || strings.HasPrefix(s, "'") {
		return "", "", false
	}
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case ':':
			if !inS && !inD && (i == len(s)-1 || s[i+1] == ' ') {
				return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
			}
		}
	}
	return "", "", false
}

func parseMap(ls []yline, i *int, indent int) (any, error) {
	out := map[string]any{}
	for *i < len(ls) && ls[*i].indent == indent {
		k, v, ok := splitKV(ls[*i].text)
		if !ok {
			return nil, fmt.Errorf("yaml: expected 'key: value', got %q", ls[*i].text)
		}
		*i++
		switch {
		case v == "|" || v == ">":
			var parts []string
			base := -1
			for *i < len(ls) && ls[*i].indent > indent {
				if base < 0 {
					base = ls[*i].indent
				}
				parts = append(parts, strings.TrimRight(ls[*i].raw[min(base, len(ls[*i].raw)):], " "))
				*i++
			}
			sep := "\n"
			if v == ">" {
				sep = " "
			}
			out[k] = strings.Join(parts, sep)
		case v == "":
			if *i < len(ls) && (ls[*i].indent > indent || (ls[*i].indent == indent && strings.HasPrefix(ls[*i].text, "- "))) {
				bi := ls[*i].indent
				val, err := parseBlock(ls, i, bi)
				if err != nil {
					return nil, err
				}
				out[k] = val
			} else {
				out[k] = nil
			}
		default:
			out[k] = scalar(v)
		}
	}
	return out, nil
}

func scalar(s string) any {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"") && len(s) >= 2:
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
		return s[1 : len(s)-1]
	case strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'") && len(s) >= 2:
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	case strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"):
		out := []any{}
		for _, p := range splitTop(s[1 : len(s)-1]) {
			out = append(out, scalar(p))
		}
		return out
	case strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}"):
		out := map[string]any{}
		for _, p := range splitTop(s[1 : len(s)-1]) {
			if k, v, ok := splitKV(p); ok {
				out[k] = scalar(v)
			}
		}
		return out
	case s == "true":
		return true
	case s == "false":
		return false
	case s == "null" || s == "~":
		return nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return s
}

// splitTop splits on commas that are outside quotes and brackets.
func splitTop(s string) []string {
	var out []string
	depth, start := 0, 0
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case '[', '{':
			if !inS && !inD {
				depth++
			}
		case ']', '}':
			if !inS && !inD {
				depth--
			}
		case ',':
			if !inS && !inD && depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if t := strings.TrimSpace(s[start:]); t != "" {
		out = append(out, t)
	}
	return out
}
