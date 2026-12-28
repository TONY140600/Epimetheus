// Package proxy implements the Epimetheus egress proxy: record, replay, guarded
// (pre-execution policy gate with approvals and outbox) and the MCP wrapper.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

// ReplayCfg configures deterministic replay: events with seq <= UntilSeq are
// answered from the ledger; everything after goes live (and is recorded).
type ReplayCfg struct {
	BranchID       string
	UntilSeq       int
	Strict         bool
	OverrideModel  string
	OverrideSystem string
}

// Config configures an Engine.
type Config struct {
	Store     *ledger.Store
	Rules     *rules.RuleSet
	Switches  *rules.Switches // which rules are on; nil = all of them
	Mode      string          // live | guarded
	Upstreams map[string]string
	// AllowWebSocket lists the providers whose WebSocket connections may be opened.
	AllowWebSocket map[string]bool
	HoldTimeout    time.Duration
	OutboxDelay    time.Duration
	// DelayIrreversible sends irreversible calls after OutboxDelay unless canceled, instead of
	// holding them for approval (the default).
	DelayIrreversible bool
	ScrubPII          bool
	RunName           string
	RunID             string // attach to an existing run instead of creating one
	Replay            *ReplayCfg
	NotifyURL         string // webhook (Slack-compatible "text" field) called when an approval is requested
	Meta              map[string]string
	Logf              func(string, ...any)
}

// DefaultUpstreams are the well-known provider aliases.
func DefaultUpstreams() map[string]string {
	return map[string]string{
		"openai": "https://api.openai.com", "anthropic": "https://api.anthropic.com",
		"github":   "https://api.github.com",
		"sendgrid": "https://api.sendgrid.com", "twilio": "https://api.twilio.com",
		"slack": "https://slack.com", "resend": "https://api.resend.com",
	}
}

// Engine is the core runtime shared by the HTTP proxy and the MCP wrapper.
type Engine struct {
	dispatched sync.Map // outbox IDs already sent by this process
	cfg        Config
	st         *ledger.Store
	sc         ledger.Scrubber
	run        *ledger.Run
	branch     *ledger.Branch
	client     *http.Client

	mu      sync.Mutex
	used    map[string]bool
	lastEv  map[string]string
	virtual time.Time
	cache   map[string][2]any
}

// New creates an Engine and its run (or attaches to the replay branch).
func New(cfg Config) (*Engine, error) {
	if cfg.Mode == "" {
		cfg.Mode = "guarded"
	}
	if cfg.HoldTimeout == 0 {
		cfg.HoldTimeout = 10 * time.Minute
	}
	if cfg.OutboxDelay == 0 {
		cfg.OutboxDelay = 60 * time.Second
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.Upstreams == nil {
		cfg.Upstreams = DefaultUpstreams()
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, MaxIdleConnsPerHost: 64, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}
	e := &Engine{cfg: cfg, st: cfg.Store, sc: ledger.Scrubber{PII: cfg.ScrubPII},
		client: &http.Client{Transport: KeyTransport(tr), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		used:   map[string]bool{}, lastEv: map[string]string{}, cache: map[string][2]any{}}
	switch {
	case cfg.Replay != nil:
		e.branch = e.st.Branch(cfg.Replay.BranchID)
		if e.branch == nil {
			return nil, errors.New("replay branch not found")
		}
		e.run = e.st.Run(e.branch.RunID)
	case cfg.RunID != "":
		r, b, err := e.st.ResolveRef(cfg.RunID)
		if err != nil {
			return nil, err
		}
		e.run, e.branch = r, b
	default:
		e.run, e.branch = e.st.CreateRun(cfg.RunName, cfg.Mode, cfg.Meta)
	}
	e.virtual = time.Now().UTC()
	return e, nil
}

func (e *Engine) Run() *ledger.Run       { return e.run }
func (e *Engine) Branch() *ledger.Branch { return e.branch }
func (e *Engine) Store() *ledger.Store   { return e.st }
func (e *Engine) Mode() string           { return e.cfg.Mode }

// Start launches background workers (outbox dispatcher) until ctx is done.
func (e *Engine) Start(ctx context.Context) {
	go e.outboxLoop(ctx)
	if e.cfg.Switches != nil {
		go func() {
			t := time.NewTicker(200 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					e.cfg.Switches.Poll()
				}
			}
		}()
	}
}

// switched applies the rule switches (guarded mode only). off is true when the rule is off.
func (e *Engine) switched(r *rules.Rule) (out *rules.Rule, note string, off bool) {
	if r == nil || e.cfg.Switches == nil || e.cfg.Mode != "guarded" {
		return r, "", false
	}
	out, note = e.cfg.Switches.Apply(r)
	return out, note, out == nil
}

// target selects the run/branch for a request (X-Epimetheus-Run header supports many runs per proxy).
func (e *Engine) target(r *http.Request) (*ledger.Run, *ledger.Branch) {
	ref := r.Header.Get("X-Epimetheus-Run")
	if ref == "" || e.cfg.Replay != nil {
		return e.run, e.branch
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.cache[ref]; ok {
		return c[0].(*ledger.Run), c[1].(*ledger.Branch)
	}
	run, br, err := e.st.ResolveRef(ref)
	if err != nil {
		run, br = e.st.CreateRun(ref, e.cfg.Mode, e.cfg.Meta)
	}
	e.cache[ref] = [2]any{run, br}
	return run, br
}

// ---------- helpers ----------

var hopByHop = map[string]bool{"connection": true, "keep-alive": true, "proxy-authenticate": true, "proxy-authorization": true,
	"te": true, "trailer": true, "transfer-encoding": true, "upgrade": true, "accept-encoding": true, "content-length": true,
	// Some services let these turn a POST into another method than the one that was judged.
	"x-http-method-override": true, "x-method-override": true, "x-http-method": true}

func canonicalRequestHash(method, provider, path, rawQuery string, body []byte) string {
	q, _ := url.ParseQuery(rawQuery)
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var qs []string
	for _, k := range keys {
		vs := q[k]
		sort.Strings(vs)
		qs = append(qs, k+"="+strings.Join(vs, ","))
	}
	cb := body
	var v any
	if dec := json.NewDecoder(bytes.NewReader(body)); len(body) > 0 && dec.Decode(&v) == nil {
		if b, err := json.Marshal(v); err == nil {
			cb = b
		}
	}
	return "sha256:" + ledger.SHA256Hex([]byte(method+"\n"+provider+"\n"+path+"\n"+strings.Join(qs, "&")+"\n"+string(cb)))
}

func parseBody(contentType string, b []byte) any {
	if len(b) == 0 {
		return nil
	}
	// Some clients (curl -d) label a JSON body as a form: a body that is a valid JSON
	// object or array is read as JSON, or compensation templates cannot resolve its fields.
	if strings.Contains(contentType, "x-www-form-urlencoded") && !isJSONDocument(b) {
		vals, _ := url.ParseQuery(string(b))
		m := map[string]any{}
		for k, v := range vals {
			if len(v) == 1 {
				m[k] = v[0]
			} else {
				arr := make([]any, len(v))
				for i := range v {
					arr[i] = v[i]
				}
				m[k] = arr
			}
		}
		return m
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&v) == nil {
		return v
	}
	return string(b)
}

func isJSONDocument(b []byte) bool {
	t := bytes.TrimSpace(b)
	return len(t) > 0 && (t[0] == '{' || t[0] == '[') && json.Valid(t)
}

func headerMap(h http.Header) map[string]any {
	m := map[string]any{}
	for k, v := range h {
		m[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return m
}

func filterRespHeaders(h http.Header) map[string][]string {
	out := map[string][]string{}
	for k, v := range h {
		lk := strings.ToLower(k)
		if hopByHop[lk] || lk == "date" || lk == "content-encoding" || ledger.SensitiveHeader(k) {
			continue
		}
		out[k] = v
	}
	return out
}

func (e *Engine) logf(f string, a ...any) { e.cfg.Logf(f, a...) }

// parentEvent returns the id of the previous event of the branch.
func (e *Engine) parentEvent(br *ledger.Branch) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if id, ok := e.lastEv[br.ID]; ok {
		return id
	}
	h := e.st.History(br.ID)
	if len(h) > 0 {
		return h[len(h)-1].EventID
	}
	return br.ParentEventID
}

func (e *Engine) setLast(br *ledger.Branch, id string) {
	e.mu.Lock()
	e.lastEv[br.ID] = id
	e.mu.Unlock()
}

// extractUsage reads model and token usage from LLM JSON or SSE payloads.
func extractUsage(body []byte) (in, out int) {
	scan := func(raw []byte) {
		var v struct {
			Usage *struct {
				PT int `json:"prompt_tokens"`
				CT int `json:"completion_tokens"`
				IT int `json:"input_tokens"`
				OT int `json:"output_tokens"`
			} `json:"usage"`
			Message *struct {
				Usage *struct {
					IT int `json:"input_tokens"`
					OT int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &v) != nil {
			return
		}
		up := func(i, o int) {
			if i > in {
				in = i
			}
			if o > out {
				out = o
			}
		}
		if v.Usage != nil {
			up(v.Usage.PT+v.Usage.IT, v.Usage.CT+v.Usage.OT)
		}
		if v.Message != nil && v.Message.Usage != nil {
			up(v.Message.Usage.IT, v.Message.Usage.OT)
		}
	}
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		scan(body)
		return
	}
	for _, ln := range bytes.Split(body, []byte("\n")) {
		if bytes.HasPrefix(ln, []byte("data:")) {
			scan(bytes.TrimSpace(ln[5:]))
		}
	}
	return
}

// applyOverrides rewrites the model / system prompt of a live LLM request (replay what-if).
func applyOverrides(body []byte, model, system string) []byte {
	if model == "" && system == "" {
		return body
	}
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	if model != "" {
		m["model"] = model
	}
	if system != "" {
		if _, ok := m["system"]; ok {
			m["system"] = system
		} else if msgs, ok := m["messages"].([]any); ok {
			if len(msgs) > 0 {
				if f, ok := msgs[0].(map[string]any); ok && (f["role"] == "system" || f["role"] == "developer") {
					f["content"] = system
					goto done
				}
			}
			m["messages"] = append([]any{map[string]any{"role": "system", "content": system}}, msgs...)
		} else {
			m["system"] = system
		}
	}
done:
	b, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return b
}

// ---------- replay ----------

func replayable(ev *ledger.Event) bool {
	return ev.ResponseBlob != "" && ev.CompensatesEventID == "" && ev.Kind != ledger.KindToolCallHeld
}

// lookupReplay returns the cached event that answers a request, or (nil, divergence message).
func (e *Engine) lookupReplay(hash string) (*ledger.Event, string) {
	rc := e.cfg.Replay
	if rc == nil {
		return nil, ""
	}
	var pool []*ledger.Event
	for _, ev := range e.st.History(rc.BranchID) {
		if ev.Seq <= rc.UntilSeq && replayable(ev) {
			pool = append(pool, ev)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var unused []*ledger.Event
	for _, ev := range pool {
		if !e.used[ev.EventID] {
			unused = append(unused, ev)
		}
	}
	if len(unused) == 0 {
		return nil, ""
	}
	if unused[0].RequestHash == hash {
		e.used[unused[0].EventID] = true
		return unused[0], ""
	}
	for _, ev := range unused {
		if ev.RequestHash == hash {
			e.used[ev.EventID] = true
			return ev, ""
		}
	}
	return nil, fmt.Sprintf("request does not match recorded event seq=%d (%s %s)", unused[0].Seq, unused[0].Metadata.Method, unused[0].Metadata.Path)
}

func (e *Engine) serveCached(w http.ResponseWriter, ev *ledger.Event) {
	body, err := e.st.GetBlob(ev.ResponseBlob)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "epimetheus_replay_blob_missing", "event_id": ev.EventID})
		return
	}
	for k, v := range ev.Metadata.RespHeaders {
		for _, x := range v {
			w.Header().Add(k, x)
		}
	}
	e.mu.Lock()
	e.virtual = ev.TimestampVirtual
	e.mu.Unlock()
	w.Header().Set("Date", ev.TimestampVirtual.UTC().Format(http.TimeFormat))
	w.Header().Set("X-Epimetheus-Replay", "true")
	w.Header().Set("X-Epimetheus-Seq", fmt.Sprint(ev.Seq))
	w.Header().Set("X-Epimetheus-Event", ev.EventID)
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(ev.Metadata.StatusCode)
	_, _ = w.Write(body)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprint(len(b)))
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

// ---------- approvals ----------

// HoldTimeout is how long a held call waits for a decision before it is answered with 504.
func (e *Engine) HoldTimeout() time.Duration { return e.cfg.HoldTimeout }

// hold registers the HELD event + approval and blocks until a decision, timeout or disconnect.
func (e *Engine) hold(ctx context.Context, ev *ledger.Event, method, target string, preview []byte, reason string) *ledger.Approval {
	if g := e.activeGrant(ev, method, target); g != nil {
		ev.Metadata.ApprovalID = g.ID
		ev.Metadata.Reason += " (auto-approved by grant " + g.ID + ")"
		e.logf("GRANT seq=%d %s %s auto-approved by %s", ev.Seq, method, target, g.ID)
		return &ledger.Approval{ID: g.ID, Status: "APPROVED", DecisionMsg: "grant"}
	}
	pv := e.sc.Bytes(preview)
	if len(pv) > 2000 {
		pv = append(pv[:2000:2000], fmt.Sprintf("\n… CUT: only the first 2000 of %d bytes are shown", len(pv))...)
	}
	a := &ledger.Approval{ID: ledger.NewID("appr"), RunID: ev.RunID, BranchID: ev.BranchID, EventID: ev.EventID, RequestHash: ev.RequestHash, Seq: ev.Seq,
		Method: method, Target: target, Preview: string(pv), Reason: reason, Status: "PENDING", CreatedAt: time.Now().UTC()}
	ev.Kind = ledger.KindToolCallHeld
	ev.Metadata.ApprovalID = a.ID
	e.st.PutApproval(a)
	e.st.PutEvent(ev)
	e.logf("HOLD  seq=%d %s %s (%s) -> approval %s", ev.Seq, method, target, reason, a.ID)
	go e.notify(*a)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(e.cfg.HoldTimeout)
	defer deadline.Stop()
	finish := func(status string) *ledger.Approval {
		c := *e.st.Approval(a.ID)
		// A record saying APPROVED that the loop refused must not be picked up on the way out.
		if c.Status == "PENDING" || c.Status == "APPROVED" && (!DecisionTrusted(&c) || !sameCall(a, &c)) {
			c.Status, c.DecidedAt = status, time.Now().UTC()
			e.st.PutApproval(&c)
		}
		return &c
	}
	warned := false
	for {
		select {
		case <-ctx.Done():
			return finish("ABANDONED")
		case <-deadline.C:
			return finish("TIMEOUT")
		case <-tick.C:
			_ = e.st.Refresh()
			if cur := e.st.Approval(a.ID); cur != nil && cur.Status != "PENDING" {
				if !DecisionTrusted(cur) {
					if !warned {
						warned = true
						e.logf("IGNORED approval for %s: signed approvals are required and this decision has no valid signature (forged or unsigned)", a.ID)
					}
					continue
				}
				if cur.Status == "APPROVED" && !sameCall(a, cur) {
					if !warned {
						warned = true
						e.logf("IGNORED approval for %s: the record was altered after the call was held", a.ID)
					}
					continue
				}
				c := *cur
				return &c
			}
		}
	}
}

// activeGrant finds an unexpired approval grant covering an identical request of the same run.
// Irreversible calls are asked every time.
func (e *Engine) activeGrant(ev *ledger.Event, method, target string) *ledger.Approval {
	if ev.EffectClass == ledger.Irreversible {
		return nil
	}
	runID := ev.RunID
	now := time.Now()
	for _, a := range e.st.Approvals() {
		if a.Status == "APPROVED" && DecisionTrusted(a) && a.RunID == runID && a.Method == method && a.Target == target && a.RequestHash == ev.RequestHash && a.GrantUntil.After(now) {
			return a
		}
	}
	return nil
}

func (e *Engine) notify(a ledger.Approval) {
	if e.cfg.NotifyURL == "" {
		return
	}
	text := fmt.Sprintf("⏸ Epimetheus approval needed — %s %s (%s)\nApprove: epimetheus approvals approve %s\nReject:  epimetheus approvals reject %s --reason \"...\"",
		a.Method, a.Target, a.Reason, a.ID, a.ID)
	b, _ := json.Marshal(map[string]any{"text": text, "approval": a})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", e.cfg.NotifyURL, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := e.client.Do(req); err != nil {
		e.logf("notify failed: %v", err)
	} else {
		resp.Body.Close()
	}
}

// Decide records a human/agent decision for an approval. status: APPROVED | REJECTED.
// grant > 0 (APPROVED only) auto-approves identical calls of the same run for that long.
func Decide(st *ledger.Store, id, status, msg, modifiedBody string, grant time.Duration) error {
	_ = st.Refresh()
	a := st.Approval(id)
	if a == nil {
		return fmt.Errorf("approval %s not found", id)
	}
	if a.Status != "PENDING" && DecisionTrusted(a) {
		return fmt.Errorf("approval %s already %s", id, a.Status)
	}
	if status == "APPROVED" && ApproverKeyRequired() && !HasApproverSigner() {
		return errors.New("this proxy only accepts approvals signed with the approver key: use `epimetheus approvals approve` with --approver-key (or the inspector started by `epimetheus ui`)")
	}
	c := *a
	c.Status, c.DecisionMsg, c.ModifiedBody, c.DecidedAt = status, msg, modifiedBody, time.Now().UTC()
	// A grant repeats the original request, so it cannot go with an edited body.
	if status == "APPROVED" && grant > 0 && modifiedBody == "" {
		c.GrantUntil = time.Now().UTC().Add(grant)
	}
	if status == "APPROVED" && (ApprovalKeySet() || HasApproverSigner()) {
		c.Sig = signDecision(&c)
	}
	st.PutApproval(&c)
	st.Flush()
	return nil
}

// CancelOutbox cancels a queued irreversible dispatch before it is sent.
func CancelOutbox(st *ledger.Store, id string) error {
	_ = st.Refresh()
	o := st.Outbox(id)
	if o == nil {
		return fmt.Errorf("outbox entry %s not found", id)
	}
	if o.Status != "QUEUED" {
		return fmt.Errorf("outbox entry %s is already %s", id, o.Status)
	}
	c := *o
	c.Status = "CANCELED"
	st.PutOutbox(&c)
	if ev := st.Event(o.EventID); ev != nil {
		ce := *ev
		ce.Kind = ledger.KindOutboxCanceled
		st.PutEvent(&ce)
	}
	st.Flush()
	return nil
}
