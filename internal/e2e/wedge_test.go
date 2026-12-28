package e2e

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/report"
	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/saga"
)

func mk(t *testing.T, up, mode, notify string, extra string) (*proxy.Engine, *httptest.Server, *ledger.Store) {
	t.Helper()
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rs, _ := rules.Load("")
	if extra != "" {
		pr, err := rules.Parse([]byte(extra), "extra.yaml")
		if err != nil {
			t.Fatal(err)
		}
		rs.Rules = append(pr, rs.Rules...)
	}
	ups := proxy.DefaultUpstreams()
	ups["github"], ups["foo"], ups["anthropic"] = up, up, up
	eng, err := proxy.New(proxy.Config{Store: st, Rules: rs, Mode: mode, Upstreams: ups, HoldTimeout: 10 * time.Second,
		NotifyURL: notify, RunName: "wedge", ScrubPII: true})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(eng)
	t.Cleanup(srv.Close)
	return eng, srv, st
}

func waitPending(t *testing.T, st *ledger.Store) *ledger.Approval {
	t.Helper()
	for i := 0; i < 100; i++ {
		time.Sleep(50 * time.Millisecond)
		_ = st.Refresh()
		for _, a := range st.Approvals() {
			if a.Status == "PENDING" {
				return a
			}
		}
	}
	t.Fatal("no pending approval")
	return nil
}

func TestUndoLastIsIncrementalAndKeepsRunOpen(t *testing.T) {
	up, upSrv := newUpstream()
	defer upSrv.Close()
	eng, srv, st := mk(t, upSrv.URL, "guarded", "", "")
	for i := 0; i < 3; i++ {
		do(t, srv.URL+"/github", "POST", "/repos/o/r/issues", `{"title":"x"}`)
	}
	run, br := eng.Run(), eng.Branch()
	for _, want := range []string{"PATCH /repos/o/r/issues/3", "PATCH /repos/o/r/issues/2"} {
		mark := len(up.all())
		rep, err := saga.Rollback(context.Background(), st, run, br, saga.Options{Last: 1, Apply: true})
		if err != nil || rep.Status != "UNDONE" || len(rep.Items) != 1 {
			t.Fatalf("undo --last 1: %+v %v", rep, err)
		}
		if got := up.all()[mark:]; len(got) != 1 || got[0] != want {
			t.Fatalf("got %v want %s", got, want)
		}
	}
	if st.Run(run.ID).Status != "RUNNING" {
		t.Fatal("partial undo must not close the run")
	}
	mark := len(up.all())
	if _, err := saga.Rollback(context.Background(), st, run, br, saga.Options{OnlySeq: 1, Apply: true}); err != nil || up.all()[mark] != "PATCH /repos/o/r/issues/1" {
		t.Fatalf("undo --seq 1 failed: %v", up.all()[mark:])
	}
}

func TestGrantAutoApprovesIdenticalCalls(t *testing.T) {
	up, upSrv := newUpstream()
	defer upSrv.Close()
	_, srv, st := mk(t, upSrv.URL, "guarded", "", "")
	done := make(chan int, 1)
	go func() { r, _ := do(t, srv.URL+"/foo", "POST", "/anything", `{"a":1}`); done <- r.StatusCode }()
	a := waitPending(t, st)
	if err := proxy.Decide(st, a.ID, "APPROVED", "", "", time.Minute); err != nil {
		t.Fatal(err)
	}
	if c := <-done; c != 200 {
		t.Fatalf("approved call: %d", c)
	}
	start := time.Now()
	r, _ := do(t, srv.URL+"/foo", "POST", "/anything", `{"a":1}`)
	if r.StatusCode != 200 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("second identical call should be auto-approved instantly: %d %v", r.StatusCode, time.Since(start))
	}
	if n := len(st.Approvals()); n != 1 {
		t.Fatalf("expected a single approval record, got %d", n)
	}
	if up.count("POST /anything") != 2 {
		t.Fatal("both calls should reach upstream")
	}
}

func TestDenyRuleAndWebhookNotification(t *testing.T) {
	up, upSrv := newUpstream()
	defer upSrv.Close()
	var mu sync.Mutex
	var hook string
	wh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		hook, _ = m["text"].(string)
		mu.Unlock()
	}))
	defer wh.Close()
	deny := "rules:\n  - id: no_deployments\n    provider: github\n    action: deny\n    match: { method: POST, path_pattern: \"/repos/:o/:r/deployments\" }\n"
	_, srv, st := mk(t, upSrv.URL, "guarded", wh.URL, deny)
	r, b := do(t, srv.URL+"/github", "POST", "/repos/o/r/deployments", `{}`)
	if r.StatusCode != 403 || !strings.Contains(b, "epimetheus_denied") || up.count("POST /repos/o/r/deployments") != 0 {
		t.Fatalf("deny rule: %d %s", r.StatusCode, b)
	}
	res := make(chan int, 1)
	go func() { r, _ := do(t, srv.URL+"/foo", "DELETE", "/things/1", ""); res <- r.StatusCode }()
	a := waitPending(t, st)
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	got := hook
	mu.Unlock()
	if !strings.Contains(got, "approval needed") || !strings.Contains(got, a.ID) {
		t.Fatalf("webhook not delivered: %q", got)
	}
	_ = proxy.Decide(st, a.ID, "REJECTED", "no", "", 0)
	if c := <-res; c != 403 {
		t.Fatalf("rejected: %d", c)
	}
}

func TestShadowModeReport(t *testing.T) {
	up, upSrv := newUpstream()
	defer upSrv.Close()
	eng, srv, st := mk(t, upSrv.URL, "live", "", "") // shadow: nothing is held, everything is classified
	do(t, srv.URL+"/github", "GET", "/repos/o/r/issues", "")
	do(t, srv.URL+"/github", "POST", "/repos/o/r/issues", `{"title":"a"}`)
	do(t, srv.URL+"/github", "POST", "/repos/o/r/issues", `{"title":"b"}`)
	do(t, srv.URL+"/foo", "POST", "/orders/12345/cancel", `{}`)
	do(t, srv.URL+"/foo", "POST", "/orders/67890/cancel", `{}`)
	do(t, srv.URL+"/github", "DELETE", "/repos/o/r/git/refs/heads/x", "")
	if up.count("DELETE /repos/o/r/git/refs") != 1 {
		t.Fatal("live/shadow mode must not block")
	}
	r := report.Build(st, eng.Run())
	if r.Writes != 5 || r.UndoReady != 2 || r.Uncovered != 2 || r.Gated != 3 {
		t.Fatalf("report numbers wrong: %+v", r)
	}
	if len(r.Groups) == 0 || r.Groups[0].Covered || r.Groups[0].Path != "/orders/:id/cancel" || r.Groups[0].Count != 2 {
		t.Fatalf("uncovered endpoints should be listed first and aggregated: %+v", r.Groups)
	}
	y := report.SuggestRules(r)
	if _, err := rules.Parse([]byte(y), "s.yaml"); err != nil || !strings.Contains(y, "/orders/:id/cancel") {
		t.Fatalf("suggested rules must parse and mention the endpoint: %v\n%s", err, y)
	}
}

func TestSignedApprovalsIgnoreForgedDecision(t *testing.T) {
	proxy.SetApprovalKey("operator-secret")
	t.Cleanup(func() { proxy.SetApprovalKey("") })
	up, upSrv := newUpstream()
	defer upSrv.Close()
	_, srv, st := mk(t, upSrv.URL, "guarded", "", "")
	done := make(chan int, 1)
	go func() { r, _ := do(t, srv.URL+"/foo", "POST", "/anything", `{"a":1}`); done <- r.StatusCode }()
	a := waitPending(t, st)

	// An agent with write access to the data directory forges an unsigned approval.
	forged := *a
	forged.Status, forged.DecidedAt = "APPROVED", time.Now().UTC()
	st.PutApproval(&forged)
	st.Flush()
	select {
	case c := <-done:
		t.Fatalf("forged approval was honoured (status %d)", c)
	case <-time.After(1200 * time.Millisecond):
	}
	if up.count("POST /anything") != 0 {
		t.Fatal("call reached the upstream on a forged approval")
	}

	// The operator (holding the key) can still decide, overriding the forged record.
	if err := proxy.Decide(st, a.ID, "APPROVED", "", "", 0); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-done:
		if c != 200 {
			t.Fatalf("signed approval: %d", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("signed approval was not honoured")
	}
	if up.count("POST /anything") != 1 {
		t.Fatal("expected exactly one upstream call")
	}
}

func TestSignedApprovalsDoNotBlockRejection(t *testing.T) {
	proxy.SetApprovalKey("operator-secret")
	t.Cleanup(func() { proxy.SetApprovalKey("") })
	up, upSrv := newUpstream()
	defer upSrv.Close()
	_, srv, st := mk(t, upSrv.URL, "guarded", "", "")
	done := make(chan int, 1)
	go func() { r, _ := do(t, srv.URL+"/foo", "POST", "/anything", `{"a":1}`); done <- r.StatusCode }()
	a := waitPending(t, st)
	rej := *a
	rej.Status = "REJECTED"
	st.PutApproval(&rej) // unsigned rejection is always safe to honour
	st.Flush()
	if c := <-done; c != 403 {
		t.Fatalf("rejection: %d", c)
	}
	if up.count("POST /anything") != 0 {
		t.Fatal("rejected call executed")
	}
}

func TestApproverKeyModeHoldsNoSigningSecret(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	if err := proxy.SetApproverPublicKey(base64.StdEncoding.EncodeToString(pub)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.SetApproverPublicKey(""); proxy.SetApproverSigner(nil) })
	up, upSrv := newUpstream()
	defer upSrv.Close()
	_, srv, st := mk(t, upSrv.URL, "guarded", "", "")
	done := make(chan int, 1)
	go func() { r, _ := do(t, srv.URL+"/foo", "POST", "/anything", `{"a":1}`); done <- r.StatusCode }()
	a := waitPending(t, st)

	// The proxy process (and so the inspector) cannot approve: it has no private key.
	if err := proxy.Decide(st, a.ID, "APPROVED", "", "", 0); err == nil {
		t.Fatal("approval without the private key must be refused")
	}
	// A forged decision signed with some other key is ignored.
	_, other, _ := ed25519.GenerateKey(nil)
	proxy.SetApproverSigner(other)
	if err := proxy.Decide(st, a.ID, "APPROVED", "", "", 0); err != nil {
		t.Fatal(err)
	}
	proxy.SetApproverSigner(nil)
	select {
	case c := <-done:
		t.Fatalf("approval signed with the wrong key was honoured (%d)", c)
	case <-time.After(1200 * time.Millisecond):
	}
	// The operator's key works and overrides the forged record.
	proxy.SetApproverSigner(priv)
	if err := proxy.Decide(st, a.ID, "APPROVED", "", "", 0); err != nil {
		t.Fatal(err)
	}
	proxy.SetApproverSigner(nil)
	select {
	case c := <-done:
		if c != 200 {
			t.Fatalf("status %d", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("approval signed with the operator key was not honoured")
	}
	if up.count("POST /anything") != 1 {
		t.Fatal("expected one upstream call")
	}
}
