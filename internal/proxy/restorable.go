package proxy

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/tony140600/epimetheus/internal/rules"
)

// firstItem matches a template expression that only ever looks at the first element of a list.
var firstItem = regexp.MustCompile(`(req\.body(?:\.\w+)*|before\.body|res\.body)\[0\]`)

// notRestorable says, before anything is sent, why the inverse of a write would be missing or
// incomplete. "" means no such reason is known. It cannot foresee a failure that depends on the
// upstream response or on the inverse itself.
func notRestorable(rule *rules.Rule, reqCtx map[string]any, before any) string {
	c := rule.Compensate
	if c == nil || c.Strategy == "none" {
		return "the rule stores no inverse"
	}
	ctx := map[string]any{"req": reqCtx, "before": map[string]any{"body": before}}
	if rule.Before != "" && before == nil {
		return "the previous state could not be read"
	}
	if why := partialBefore(rule, reqCtx, before); why != "" {
		return why
	}
	if headers, ok := reqCtx["headers"].(map[string]any); ok {
		for k, v := range headers {
			if strings.EqualFold(k, "Prefer") && strings.Contains(fmt.Sprint(v), "resolution=") {
				return "an upsert may overwrite rows that the inverse would delete"
			}
		}
	}
	for _, tpl := range []string{c.URLTemplate, c.BodyTemplate} {
		for _, m := range firstItem.FindAllStringSubmatch(tpl, -1) {
			path := m[1]
			if path == "res.body" { // a list response mirrors a list request
				path = "req.body"
			}
			if v, ok := rules.Lookup(ctx, path); ok {
				if list, ok := v.([]any); ok && len(list) > 1 {
					return "the inverse would restore only the first of several items"
				}
			}
		}
		if !strings.Contains(tpl, "res.") {
			var err error
			if tpl == c.BodyTemplate {
				_, err = rules.RenderBody(tpl, c.Headers, ctx)
			} else {
				_, err = rules.Render(tpl, ctx)
			}
			if err != nil {
				return "the inverse cannot be built from this request"
			}
		}
	}
	return ""
}

// maxBeforeRows is the usual row limit of a PostgREST response: a list this long may be cut off.
const maxBeforeRows = 1000

// partialBefore reports a saved state that may not hold everything the write changes.
func partialBefore(rule *rules.Rule, reqCtx map[string]any, before any) string {
	if rule.Before == "" {
		return ""
	}
	if query, ok := reqCtx["query"].(map[string]any); ok {
		for _, k := range []string{"select", "limit", "offset"} {
			if _, has := query[k]; has && strings.Contains(rule.Before, "rawquery") {
				return "the previous state would be read only in part (" + k + " in the query)"
			}
		}
	}
	if list, ok := before.([]any); ok && len(list) >= maxBeforeRows {
		return "too many items to be sure all of them were saved"
	}
	return ""
}
