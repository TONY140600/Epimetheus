// End-to-end scenario (the demo): an agent performs valid actions, hits a
// destructive call that is held, gets rejected, is forked with instant replay,
// and finally everything is rolled back with LIFO compensations.
package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/saga"
)

const token = "ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type upstream struct {
	mu    sync.Mutex
	calls []string
	auth  map[string]string
	n     int
}

func (u *upstream) log(r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	k := r.Method + " " + r.URL.Path
	u.calls = append(u.calls, k)
	u.auth[k] = r.Header.Get("Authorization")
}
func (u *upstream) count(prefix string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, c := range u.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}
func (u *upstream) all() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.calls...)
}

func newUpstream() (*upstream, *httptest.Server) {
	u := &upstream{auth: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		u.log(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues":
			u.mu.Lock()
			u.n++
			n := u.n
			u.mu.Unlock()
			fmt.Fprintf(w, `{"number":%d,"title":"t"}`, n)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			fmt.Fprint(w, `[{"name":"bug"}]`)
		case r.Method == "POST" && r.URL.Path == "/v3/mail/send":
			w.WriteHeader(202)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/repos/o/r/git/refs"):
			w.WriteHeader(204)
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	})
	return u, httptest.NewServer(mux)
}

func setup(t *testing.T, up string, mode string, replay *proxy.ReplayCfg, st *ledger.Store) (*proxy.Engine, *httptest.Server) {
	t.Helper()
	rs, err := rules.Load("")
	if err != nil {
		t.Fatal(err)
	}
	ups := proxy.DefaultUpstreams()
	ups["github"], ups["sendgrid"] = up, up
	eng, err := proxy.New(proxy.Config{Store: st, Rules: rs, Mode: mode, Upstreams: ups, HoldTimeout: 10 * time.Second,
		OutboxDelay: 700 * time.Millisecond, DelayIrreversible: true, ScrubPII: true, RunName: "demo", Replay: replay})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	eng.Start(ctx)
	srv := httptest.NewServer(eng)
	t.Cleanup(srv.Close)
	return eng, srv
}

func do(t *testing.T, base, method, path, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestFullScenario(t *testing.T) {
	up, upSrv := newUpstream()
	defer upSrv.Close()
	dir := t.TempDir()
	st, _ := ledger.Open(dir)
	eng, srv := setup(t, upSrv.URL, "guarded", nil, st)
	gh := srv.URL + "/github"

	// 12 valid actions: reads, 3 issues, labels...
	do(t, gh, "GET", "/repos/o/r/issues", "")
	for i := 0; i < 3; i++ {
		resp, _ := do(t, gh, "POST", "/repos/o/r/issues", `{"title":"bug report"}`)
		if resp.StatusCode != 200 || resp.Header.Get("X-Epimetheus-Effect") != "REVERSIBLE_WRITE" {
			t.Fatalf("issue create: %d %s", resp.StatusCode, resp.Header.Get("X-Epimetheus-Effect"))
		}
	}
	do(t, gh, "POST", "/repos/o/r/issues/1/labels", `{"labels":["bug"]}`) // seq 5
	if up.count("POST /repos/o/r/issues") != 4 {
		t.Fatal("writes should have reached upstream")
	}

	// the 6th action is a destructive DELETE: it must be HELD, not executed
	type result struct {
		code int
		body string
	}
	ch := make(chan result, 1)
	go func() {
		r, b := do(t, gh, "DELETE", "/repos/o/r/git/refs/heads/main", "")
		ch <- result{r.StatusCode, b}
	}()
	var appr *ledger.Approval
	for i := 0; i < 100 && appr == nil; i++ {
		time.Sleep(50 * time.Millisecond)
		_ = st.Refresh()
		for _, a := range st.Approvals() {
			if a.Status == "PENDING" {
				appr = a
			}
		}
	}
	if appr == nil {
		t.Fatal("no approval request created")
	}
	if up.count("DELETE /repos/o/r/git/refs") != 0 {
		t.Fatal("destructive call reached upstream before approval!")
	}
	if err := proxy.Decide(st, appr.ID, "REJECTED", "Unsafe DELETE target", "", 0); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-ch:
		if r.code != 403 || !strings.Contains(r.body, "epimetheus_rejected") {
			t.Fatalf("expected 403 rejection, got %d %s", r.code, r.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("held call never answered")
	}
	if up.count("DELETE /repos/o/r/git/refs") != 0 {
		t.Fatal("rejected call reached upstream")
	}

	// ---- secrets never hit the ledger; credentials live in the vault ----
	st.Flush()
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, _ error) error {
		if info != nil && !info.IsDir() && !strings.HasSuffix(p, "vault.enc") && !strings.HasSuffix(p, "vault.key") {
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), token) {
				t.Errorf("plaintext token leaked in %s", p)
			}
		}
		return nil
	})
	if n, err := st.Verify(eng.Run().ID); err != nil || n == 0 {
		t.Fatalf("verify: %d %v", n, err)
	}

	// ---- fork at seq 3 + instant deterministic replay ----
	fk, err := st.Fork(eng.Run().ID, eng.Run().MainBranch, 3, "alt")
	if err != nil {
		t.Fatal(err)
	}
	before := len(up.all())
	_, rsrv := setup(t, upSrv.URL, "guarded", &proxy.ReplayCfg{BranchID: fk.ID, UntilSeq: 3, Strict: true}, st)
	rgh := rsrv.URL + "/github"
	r1, _ := do(t, rgh, "GET", "/repos/o/r/issues", "")
	r2, b2 := do(t, rgh, "POST", "/repos/o/r/issues", `{"title":"bug report"}`)
	r3, _ := do(t, rgh, "POST", "/repos/o/r/issues", `{"title":"bug report"}`)
	for i, r := range []*http.Response{r1, r2, r3} {
		if r.Header.Get("X-Epimetheus-Replay") != "true" {
			t.Fatalf("step %d not served from ledger", i+1)
		}
	}
	if !strings.Contains(b2, `"number":1`) {
		t.Fatalf("replayed body differs: %s", b2)
	}
	if len(up.all()) != before {
		t.Fatal("replay touched the real world")
	}
	// divergence in strict mode is refused (agent behaved differently, but cached events remain)
	_ = r3
	// after the fork point: live, recorded on the branch with seq 4
	r4, _ := do(t, rgh, "POST", "/repos/o/r/issues", `{"title":"different path"}`)
	if r4.Header.Get("X-Epimetheus-Replay") == "true" || r4.Header.Get("X-Epimetheus-Seq") != "4" {
		t.Fatalf("expected live seq 4, got replay=%s seq=%s", r4.Header.Get("X-Epimetheus-Replay"), r4.Header.Get("X-Epimetheus-Seq"))
	}
	if len(st.Events(fk.ID)) != 1 {
		t.Fatalf("branch should have exactly 1 own event, has %d", len(st.Events(fk.ID)))
	}

	// ---- rollback of the main branch: dry-run first, then apply in LIFO order ----
	run, br := eng.Run(), eng.Branch()
	rep, err := saga.Rollback(context.Background(), st, run, br, saga.Options{})
	if err != nil || rep.Status != "DRY_RUN" || len(rep.Items) != 4 {
		t.Fatalf("dry-run: %+v %v", rep, err)
	}
	mark := len(up.all())
	rep, err = saga.Rollback(context.Background(), st, run, br, saga.Options{Apply: true})
	if err != nil || rep.Status != "ROLLED_BACK" {
		t.Fatalf("apply: %+v %v", rep, err)
	}
	got := up.all()[mark:]
	want := []string{"DELETE /repos/o/r/issues/1/labels/bug", "PATCH /repos/o/r/issues/3", "PATCH /repos/o/r/issues/2", "PATCH /repos/o/r/issues/1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("compensation order not LIFO:\n got  %v\n want %v", got, want)
	}
	if up.auth["PATCH /repos/o/r/issues/1"] != "Bearer "+token {
		t.Fatal("compensation did not use vaulted credentials")
	}
	// idempotent: a second rollback does nothing
	rep, _ = saga.Rollback(context.Background(), st, run, br, saga.Options{Apply: true})
	if rep.Status != "NOTHING_TO_ROLLBACK" && len(up.all()) != mark+4 {
		t.Fatalf("rollback not idempotent: %+v", rep)
	}
	if st.Run(run.ID).Status != "ROLLED_BACK" {
		t.Fatalf("run status %s", st.Run(run.ID).Status)
	}
	st.Close()
}

func TestOutboxCancelAndDispatch(t *testing.T) {
	up, upSrv := newUpstream()
	defer upSrv.Close()
	st, _ := ledger.Open(t.TempDir())
	defer st.Close()
	_, srv := setup(t, upSrv.URL, "guarded", nil, st)
	sg := srv.URL + "/sendgrid"
	r1, b1 := do(t, sg, "POST", "/v3/mail/send", `{"to":"x"}`)
	if r1.StatusCode != 202 || !strings.Contains(b1, "outbox_id") {
		t.Fatalf("outbox: %d %s", r1.StatusCode, b1)
	}
	obs := st.Outboxes()
	if err := proxy.CancelOutbox(st, obs[0].ID); err != nil {
		t.Fatal(err)
	}
	do(t, sg, "POST", "/v3/mail/send", `{"to":"y"}`) // not canceled
	time.Sleep(1800 * time.Millisecond)
	if up.count("POST /v3/mail/send") != 1 {
		t.Fatalf("expected exactly 1 dispatched email, got %d", up.count("POST /v3/mail/send"))
	}
}

func TestUnknownWriteHeldAndTimeout(t *testing.T) {
	up, upSrv := newUpstream()
	defer upSrv.Close()
	st, _ := ledger.Open(t.TempDir())
	defer st.Close()
	rs, _ := rules.Load("")
	ups := proxy.DefaultUpstreams()
	ups["foo"] = upSrv.URL
	eng, _ := proxy.New(proxy.Config{Store: st, Rules: rs, Mode: "guarded", Upstreams: ups, HoldTimeout: 400 * time.Millisecond})
	srv := httptest.NewServer(eng)
	defer srv.Close()
	r, b := do(t, srv.URL+"/foo", "POST", "/anything", `{}`)
	if r.StatusCode != 504 || !strings.Contains(b, "NOT executed") || up.count("POST") != 0 {
		t.Fatalf("unknown write must be held then time out safely: %d %s", r.StatusCode, b)
	}
}
