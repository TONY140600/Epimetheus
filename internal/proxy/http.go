package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

const maxCapture = 64 << 20

func (e *Engine) virtualNow() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.virtual
}

func (e *Engine) control(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/_epimetheus/health":
		writeJSON(w, 200, map[string]any{"ok": true, "mode": e.cfg.Mode})
	case "/_epimetheus/clock", "/_epimetheus/seed", "/_epimetheus/run":
		writeJSON(w, 200, map[string]any{"virtual_time": e.virtualNow().Format(time.RFC3339Nano), "seed": e.run.Seed,
			"run_id": e.run.ID, "branch_id": e.branch.ID, "mode": e.cfg.Mode, "replay": e.cfg.Replay != nil})
	default:
		writeJSON(w, 404, map[string]any{"error": "unknown control endpoint"})
	}
}

// ServeHTTP handles /{provider}/{upstream path...} requests.
func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if waiting.Load() || e.st.Vault.Locked() {
		writeJSON(w, 503, map[string]any{"error": "epimetheus_locked", "message": "Epimetheus is waiting for the passphrase; nothing was sent"})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/_epimetheus/") {
		e.control(w, r)
		return
	}
	// The path stays percent-encoded: what is classified is what gets sent. Decoding it
	// would turn %23 or %3F into a fragment or query and hit a different resource.
	escaped, ok := canonicalPath(r.URL)
	if !ok {
		writeJSON(w, 400, map[string]any{"error": "epimetheus_bad_path", "message": "path has . or .. segments, or cannot be forwarded unchanged"})
		return
	}
	provider, rest, _ := strings.Cut(strings.TrimPrefix(escaped, "/"), "/")
	rest = "/" + rest
	rawQuery := strings.ReplaceAll(r.URL.RawQuery, "#", "%23") // a bare # would cut the query short
	base, ok := e.cfg.Upstreams[provider]
	if !ok {
		names := make([]string, 0)
		for k := range e.cfg.Upstreams {
			names = append(names, k)
		}
		e.cfg.Logf("BLOCK %s /%s%s: not a configured destination, nothing was sent", r.Method, provider, rest)
		writeJSON(w, 404, map[string]any{"error": "epimetheus_unknown_provider", "provider": provider, "known": names,
			"hint": "use base URL http://<proxy>/<provider>; add providers with --upstream name=https://host"})
		return
	}
	run, br := e.target(r)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
	if err != nil {
		writeJSON(w, 413, map[string]any{"error": "epimetheus_body_too_large"})
		return
	}
	method := r.Method
	hash := canonicalRequestHash(method, provider, rest, rawQuery, body)

	// ---- Replay Mode: answer from the ledger without touching the world ----
	if e.cfg.Replay != nil {
		cached, div := e.lookupReplay(hash)
		if cached != nil {
			e.serveCached(w, cached)
			return
		}
		if div != "" && e.cfg.Replay.Strict {
			writeJSON(w, 409, map[string]any{"error": "epimetheus_replay_divergence", "detail": div,
				"hint": "the agent deviated from the recorded history before the fork point; re-run with --strict=false to go live on divergence"})
			return
		}
	}

	class, rule, params, reason := e.cfg.Rules.Classify(provider, method, rest)
	rule, ruleNote, off := e.switched(rule)
	if off { // an off rule never falls back to "allow"
		class, reason = ledger.DestructiveWrite, ruleNote
	}
	seq := e.st.ReserveSeq(br.ID)
	now := time.Now().UTC()
	ev := &ledger.Event{EventID: ledger.NewID("evt"), RunID: run.ID, BranchID: br.ID, ParentEventID: e.parentEvent(br), Seq: seq,
		TimestampVirtual: now, Kind: ledger.KindToolCallCommitted, EffectClass: class, RequestHash: hash}
	path := rest
	if rawQuery != "" {
		path += "?" + rawQuery
	}
	ev.Metadata = ledger.Metadata{Provider: provider, Method: method, Path: e.sc.String(path), Reason: reason}
	e.mu.Lock()
	e.virtual = now
	e.mu.Unlock()
	guarded := e.cfg.Mode == "guarded"
	upURL := strings.TrimRight(base, "/") + rest
	if rawQuery != "" {
		upURL += "?" + rawQuery
	}
	secret, plain := ledger.SplitHeaders(r.Header)
	w.Header().Set("X-Epimetheus-Run", run.ID)
	w.Header().Set("X-Epimetheus-Seq", fmt.Sprint(seq))
	w.Header().Set("X-Epimetheus-Event", ev.EventID)
	w.Header().Set("X-Epimetheus-Effect", class)

	// A deny rule also applies to the decoded form: some servers read %2F as "/".
	if decoded, err := url.PathUnescape(rest); err == nil && decoded != rest && (rule == nil || !rule.Deny) {
		if dr, _ := e.cfg.Rules.Find(provider, method, decoded); dr != nil && dr.Deny {
			rule = dr
		}
	}
	// ---- Guarded Mode: policy deny ----
	if guarded && rule != nil && rule.Deny {
		e.synthetic(w, ev, br, body, 403, ledger.KindToolCallRejected, map[string]any{"error": "epimetheus_denied",
			"message": "Blocked by policy rule " + rule.ID, "rule": rule.ID})
		return
	}
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		e.webSocket(w, r, ev, br, upURL, path)
		return
	}
	// The request as compensation templates see it, and the state before the write.
	reqCtx := map[string]any{"method": method, "path": rest, "rawquery": rawQuery,
		"params": toAnyMap(params), "query": queryMap(r.URL.Query()), "headers": headerMap(stripSecret(r.Header)),
		"body": parseBody(r.Header.Get("Content-Type"), body)}
	var before any
	fetch := func() {
		if rule != nil && rule.Before != "" {
			if u, err := rules.RenderURL(rule.Before, map[string]any{"req": reqCtx}); err == nil {
				before = e.fetchBefore(r.Context(), strings.TrimRight(base, "/")+u, r.Header)
			}
		}
	}
	fetch()
	// ---- Guarded Mode: a "reversible" write that cannot be fully undone needs approval ----
	if guarded && class == ledger.ReversibleWrite && rule != nil {
		if why := notRestorable(rule, reqCtx, before); why != "" {
			class, reason = ledger.DestructiveWrite, reason+": "+why
			ev.EffectClass, ev.Metadata.Reason = class, reason
			w.Header().Set("X-Epimetheus-Effect", class)
		}
	}
	// ---- Guarded Mode: irreversible -> OUTBOX_DELAY, only if asked for ----
	if guarded && class == ledger.Irreversible && e.cfg.DelayIrreversible {
		e.queueOutbox(w, ev, br, upURL, body, secret, plain)
		return
	}
	// ---- Guarded Mode: destructive -> TOOL_CALL_HELD until approval ----
	mustApprove := rule != nil && rule.RequireApproval
	if guarded && (class == ledger.DestructiveWrite || class == ledger.Irreversible || mustApprove) {
		if mustApprove && class == ledger.ReversibleWrite {
			if ruleNote != "" {
				reason = ruleNote
			} else {
				reason += ": the rule requires approval, undo is not guaranteed"
			}
			ev.Metadata.Reason = reason
		}
		appr := e.hold(r.Context(), ev, method, e.sc.String(path), body, reason)
		switch appr.Status {
		case "APPROVED":
			if appr.ModifiedBody != "" {
				body = []byte(appr.ModifiedBody)
			}
			ev.Kind = ledger.KindToolCallCommitted
			if appr.ModifiedBody != "" {
				reqCtx["body"] = parseBody(r.Header.Get("Content-Type"), body)
			}
			fetch() // the state may have changed while the call was waiting
		case "REJECTED":
			e.synthetic(w, ev, br, body, 403, ledger.KindToolCallRejected, map[string]any{"error": "epimetheus_rejected",
				"message": "Action rejected by approval gate", "reason": appr.DecisionMsg, "approval_id": appr.ID})
			return
		case "ABANDONED":
			ev.Kind = ledger.KindToolCallFailed
			ev.Metadata.Reason = "client disconnected while held"
			e.st.PutEvent(ev)
			return
		default:
			e.synthetic(w, ev, br, body, 504, ledger.KindToolCallTimeout, map[string]any{"error": "epimetheus_hold_timeout",
				"message": "No approval decision before timeout; the call was NOT executed", "approval_id": appr.ID})
			return
		}
	}

	// ---- live execution ----
	origBody := body
	if e.cfg.Replay != nil && rule != nil && rule.Kind == "llm" {
		body = applyOverrides(body, e.cfg.Replay.OverrideModel, e.cfg.Replay.OverrideSystem)
	}
	reqHdr := r.Header.Clone()
	if rule != nil {
		for k, v := range rule.Inject {
			reqHdr.Set(k, v)
		}
	}
	isWrite := class != ledger.ReadOnly
	var headersRef string
	if isWrite && len(secret) > 0 {
		headersRef, _ = e.st.Vault.Put(provider, secret)
	}
	req, err := e.newUpstreamReq(r.Context(), method, upURL, reqHdr, body)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "epimetheus_bad_request", "detail": err.Error()})
		return
	}
	start := time.Now()
	resp, err := e.client.Do(req)
	if err != nil {
		e.synthetic(w, ev, br, origBody, 502, ledger.KindToolCallFailed, map[string]any{"error": "epimetheus_upstream_error", "detail": err.Error(),
			"note": "the write may or may not have been applied; check the target system before retrying"})
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		if hopByHop[strings.ToLower(k)] {
			continue
		}
		for _, x := range v {
			w.Header().Add(k, x)
		}
	}
	w.WriteHeader(resp.StatusCode)
	ct := resp.Header.Get("Content-Type")
	stream := strings.Contains(ct, "text/event-stream") || resp.ContentLength < 0
	flusher, _ := w.(http.Flusher)
	var capt bytes.Buffer
	buf := make([]byte, 32<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			if stream && flusher != nil {
				flusher.Flush()
			}
			if capt.Len() < maxCapture {
				capt.Write(buf[:n])
			} else {
				ev.Metadata.Truncated = true
			}
		}
		if rerr != nil {
			break
		}
	}
	ev.Metadata.LatencyMS = time.Since(start).Milliseconds()
	ev.Metadata.StatusCode = resp.StatusCode
	ev.Metadata.Streamed = strings.Contains(ct, "text/event-stream")
	ev.Metadata.RespHeaders = filterRespHeaders(resp.Header)
	ev.Metadata.Etag = resp.Header.Get("ETag")
	respBody := capt.Bytes()
	if rule != nil && rule.Kind == "llm" {
		var rq struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(body, &rq) == nil && rq.Model != "" {
			m := rq.Model
			ev.Metadata.Model = &m
		}
		ev.Metadata.TokensIn, ev.Metadata.TokensOut = extractUsage(respBody)
	}
	if class == ledger.ReversibleWrite && rule != nil && rule.Compensate != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// A partial inverse would be reported as a full rollback: store none.
		if before != nil {
			if b, err := json.Marshal(before); err == nil {
				ev.BeforeBlob = e.st.PutBlob(e.sc.Bytes(b))
			}
		}
		if rule == nil || notRestorable(rule, reqCtx, before) == "" {
			ev.Compensation = e.buildCompensation(rule, base, ev, reqCtx, headersRef, resp, respBody, before)
			e.seal(ev)
		}
	}
	e.commit(ev, br, origBody, respBody)
}

// seal protects the undo of an event against later edits of the ledger.
func (e *Engine) seal(ev *ledger.Event) {
	c := ev.Compensation
	if c == nil || c.Status != "READY" {
		return
	}
	command := ""
	if r := e.st.Run(ev.RunID); r != nil && c.Strategy == "mcp_inverse" {
		command = r.Meta["mcp_cmd"]
	}
	if err := e.st.Vault.Seal(ev.EventID, command, c); err != nil {
		e.logf("undo of seq %d could not be sealed and will be refused: %v", ev.Seq, err)
	}
}

func (e *Engine) commit(ev *ledger.Event, br *ledger.Branch, reqBody, respBody []byte) {
	ev.RequestBlob = e.st.PutBlob(e.sc.Bytes(reqBody))
	ev.ResponseHash = "sha256:" + ledger.SHA256Hex(respBody)
	ev.ResponseBlob = e.st.PutBlob(e.sc.Bytes(respBody))
	e.st.PutEvent(ev)
	e.setLast(br, ev.EventID)
	e.logf("#%-3d %-17s %-6s %s%s -> %d (%dms)", ev.Seq, ev.EffectClass, ev.Metadata.Method, ev.Metadata.Provider, ev.Metadata.Path, ev.Metadata.StatusCode, ev.Metadata.LatencyMS)
}

// synthetic answers the agent with an Epimetheus-generated response and records it.
func (e *Engine) synthetic(w http.ResponseWriter, ev *ledger.Event, br *ledger.Branch, reqBody []byte, code int, kind string, obj any) {
	b, _ := json.Marshal(obj)
	ev.Kind, ev.Metadata.StatusCode = kind, code
	ev.Metadata.RespHeaders = map[string][]string{"Content-Type": {"application/json"}}
	writeJSON(w, code, obj)
	e.commit(ev, br, reqBody, b)
}

func (e *Engine) newUpstreamReq(ctx context.Context, method, target string, hdr http.Header, body []byte) (*http.Request, error) {
	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		lk := strings.ToLower(k)
		if hopByHop[lk] || lk == "host" || strings.HasPrefix(lk, "x-epimetheus-") {
			continue
		}
		req.Header[k] = v
	}
	return req, nil
}

func (e *Engine) fetchBefore(ctx context.Context, target string, hdr http.Header) any {
	h := hdr.Clone()
	h.Set("Accept", "application/json")
	h.Del("Content-Type")
	h.Del("Prefer")
	req, err := e.newUpstreamReq(ctx, "GET", target, h, nil)
	if err != nil {
		return nil
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		return nil
	}
	return parseBody("application/json", b)
}

func (e *Engine) buildCompensation(rule *rules.Rule, base string, ev *ledger.Event, reqCtx map[string]any, headersRef string, resp *http.Response, respBody []byte, before any) *ledger.Compensation {
	c := &ledger.Compensation{CompID: ledger.NewID("comp"), RuleID: rule.ID, Strategy: rule.Compensate.Strategy,
		Method: rule.Compensate.Method, HeadersRef: headersRef, Status: "READY", MaxAttempt: rule.MaxAttempts,
		BackoffMS: rule.BackoffMS, MaxAgeSec: rule.MaxAgeSec, Etag: resp.Header.Get("ETag")}
	if c.MaxAttempt == 0 {
		c.MaxAttempt = 3
	}
	if c.BackoffMS == 0 {
		c.BackoffMS = 500
	}
	if c.Strategy == "none" {
		c.Status = "NONE"
		return c
	}
	ctx := map[string]any{"req": reqCtx,
		"res":    map[string]any{"status": resp.StatusCode, "headers": headerMap(resp.Header), "body": parseBody(resp.Header.Get("Content-Type"), respBody)},
		"before": map[string]any{"body": before}}
	abs := func(u string) string {
		if strings.HasPrefix(u, "/") {
			return strings.TrimRight(base, "/") + u
		}
		return u
	}
	fail := func(err error) *ledger.Compensation {
		c.Status, c.Note = "UNRESOLVED", err.Error()
		return c
	}
	switch c.Strategy {
	case "mcp_inverse":
		return fail(fmt.Errorf("mcp_inverse is only valid for MCP calls"))
	default:
		u, err := rules.RenderURL(rule.Compensate.URLTemplate, ctx)
		if err != nil {
			return fail(err)
		}
		c.URL = abs(u)
		if rule.Compensate.BodyTemplate != "" {
			if c.Body, err = rules.RenderBody(rule.Compensate.BodyTemplate, rule.Compensate.Headers, ctx); err != nil {
				return fail(err)
			}
			if rule.Compensate.OnlyRequestFields {
				if c.Body, err = onlyKeys(c.Body, reqCtx["body"]); err != nil {
					return fail(err)
				}
			}
		}
		if rule.DriftURL != "" {
			if du, err := rules.RenderURL(rule.DriftURL, ctx); err == nil {
				c.DriftURL = abs(du)
			}
		}
	}
	return c
}

func stripSecret(h http.Header) http.Header {
	out := http.Header{}
	for k, v := range h {
		if !ledger.SensitiveHeader(k) {
			out[k] = v
		}
	}
	return out
}

func toAnyMap(m map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func queryMap(q url.Values) map[string]any {
	out := map[string]any{}
	for k, v := range q {
		out[k] = strings.Join(v, ",")
	}
	return out
}

// ---------- outbox ----------

func (e *Engine) queueOutbox(w http.ResponseWriter, ev *ledger.Event, br *ledger.Branch, upURL string, body []byte, secret map[string]string, plain map[string][]string) {
	vm := map[string]string{"__body_b64": base64.StdEncoding.EncodeToString(body)}
	for k, v := range secret {
		vm[k] = v
	}
	ob := &ledger.Outbox{ID: ledger.NewID("obx"), RunID: ev.RunID, BranchID: ev.BranchID, EventID: ev.EventID, Method: ev.Metadata.Method,
		URL: upURL, Headers: map[string][]string{}, DispatchAt: time.Now().UTC().Add(e.cfg.OutboxDelay), Status: "QUEUED"}
	for k, v := range plain {
		lk := strings.ToLower(k)
		if !hopByHop[lk] && lk != "host" && !strings.HasPrefix(lk, "x-epimetheus-") {
			ob.Headers[k] = v
		}
	}
	// Kept inside the encrypted vault: what was really queued.
	vm["__bind"] = outboxBinding(ob)
	ref, err := e.st.Vault.Put("outbox", vm)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "epimetheus_vault_error", "detail": err.Error()})
		return
	}
	ob.HeadersRef = ref
	e.st.PutOutbox(ob)
	ev.Metadata.OutboxID = ob.ID
	e.logf("OUTBOX seq=%d %s %s -> %s dispatches at %s", ev.Seq, ev.Metadata.Method, ev.Metadata.Path, ob.ID, ob.DispatchAt.Format(time.TimeOnly))
	e.synthetic(w, ev, br, body, 202, ledger.KindOutboxQueued, map[string]any{"epimetheus": map[string]any{
		"status": "queued", "outbox_id": ob.ID, "dispatch_at": ob.DispatchAt.Format(time.RFC3339),
		"cancel": "epimetheus outbox cancel " + ob.ID}})
}

// outboxBinding names everything the ledger says about a queued call. Empty headers and no
// headers are the same thing after a round trip through the file.
func outboxBinding(o *ledger.Outbox) string {
	hdr := o.Headers
	if len(hdr) == 0 {
		hdr = nil
	}
	b, _ := json.Marshal([]any{o.ID, o.Method, o.URL, hdr})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (e *Engine) outboxLoop(ctx context.Context) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = e.st.Refresh()
			for _, o := range e.st.Outboxes() {
				if o.Status == "CANCELED" {
					_ = e.st.Vault.Delete(o.HeadersRef) // it cannot be queued again
				}
				if o.Status == "QUEUED" && !time.Now().Before(o.DispatchAt) {
					e.dispatch(ctx, o)
				}
			}
		}
	}
}

func (e *Engine) dispatch(ctx context.Context, o *ledger.Outbox) {
	c := *o
	c.Status = "SENDING"
	e.st.PutOutbox(&c)
	finish := func(status, result string) {
		c.Status, c.Result = status, result
		e.st.PutOutbox(&c)
		if ev := e.st.Event(o.EventID); ev != nil {
			ce := *ev
			ce.Kind = ledger.KindOutboxDispatched
			e.st.PutEvent(&ce)
		}
	}
	vm, err := e.st.Vault.Get(o.HeadersRef)
	if err != nil {
		finish("FAILED", err.Error())
		return
	}
	if vm["__bind"] != outboxBinding(o) {
		finish("FAILED", "not sent: this entry is not what the proxy queued")
		return
	}
	if _, again := e.dispatched.LoadOrStore(o.ID, true); again {
		finish("FAILED", "not sent: already sent once")
		return
	}
	if err := e.st.Vault.Delete(o.HeadersRef); err != nil {
		finish("FAILED", "not sent: "+err.Error())
		return
	}
	body, _ := base64.StdEncoding.DecodeString(vm["__body_b64"])
	h := http.Header(o.Headers).Clone()
	for k, v := range vm {
		if k != "__body_b64" && k != "__bind" {
			h.Set(k, v)
		}
	}
	req, err := e.newUpstreamReq(ctx, o.Method, o.URL, h, body)
	if err != nil {
		finish("FAILED", err.Error())
		return
	}
	resp, err := e.client.Do(req)
	if err != nil {
		finish("FAILED", err.Error())
		return
	}
	resp.Body.Close()
	finish("SENT", fmt.Sprintf("HTTP %d", resp.StatusCode))
	e.logf("OUTBOX %s dispatched: HTTP %d", o.ID, resp.StatusCode)
}

// canonicalPath returns the encoded path with one spelling per resource: unreserved
// characters are decoded and other escapes upper-cased. It reports false when the
// encoding the client sent cannot be preserved.
func canonicalPath(u *url.URL) (string, bool) {
	p := u.EscapedPath()
	if u.RawPath != "" && p != u.RawPath {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '%' || i+2 >= len(p) {
			b.WriteByte(p[i])
			continue
		}
		n, err := strconv.ParseUint(p[i+1:i+3], 16, 8)
		if err != nil {
			return "", false
		}
		if c := byte(n); c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString(strings.ToUpper(p[i : i+3]))
		}
		i += 2
	}
	out := b.String()
	return out, !hasDotSegment(out)
}

// hasDotSegment reports "." or ".." segments in any spelling. A server may resolve
// them, reaching a resource other than the one the rules classified. %2F and "\"
// count as separators, because some servers read them as "/".
func hasDotSegment(escaped string) bool {
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return true
	}
	for _, seg := range strings.FieldsFunc(decoded, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// onlyKeys keeps the members of the JSON object body whose names appear in changed.
func onlyKeys(body string, changed any) (string, error) {
	keys, ok := changed.(map[string]any)
	var row map[string]json.RawMessage
	if !ok || json.Unmarshal([]byte(body), &row) != nil {
		return "", errors.New("cannot tell which fields the request changed")
	}
	out := map[string]json.RawMessage{}
	for k := range keys {
		v, has := row[k]
		if !has {
			return "", fmt.Errorf("the previous value of %q was not saved", k)
		}
		out[k] = v
	}
	b, err := json.Marshal(out)
	return string(b), err
}
