package proxy

import (
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

func TestAlteredRecordsAreNotTheHeldCall(t *testing.T) {
	held := &ledger.Approval{ID: "a", Method: "DELETE", Target: "/prod", Preview: "x"}
	for _, change := range []func(a *ledger.Approval){
		func(a *ledger.Approval) { a.Method = "GET" },
		func(a *ledger.Approval) { a.Target = "/sandbox" },
		func(a *ledger.Approval) { a.Preview = "harmless" },
	} {
		c := *held
		change(&c)
		if sameCall(held, &c) || string(decisionBytes(held)) == string(decisionBytes(&c)) {
			t.Errorf("alteration not detected: %+v", c)
		}
	}
	o := &ledger.Outbox{ID: "o", Method: "POST", URL: "https://a/b"}
	d := *o
	d.URL = "https://a/other"
	if outboxBinding(o) == outboxBinding(&d) {
		t.Error("outbox URL is not bound")
	}
}

// A forged approval must not be executed when the wait runs out either.
func TestForgedApprovalIsNotExecutedOnTimeout(t *testing.T) {
	var reached atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer up.Close()
	pub, _, _ := ed25519.GenerateKey(nil)
	approverPub = pub
	defer func() { approverPub = nil }()
	dir := t.TempDir()
	st, _ := ledger.Open(dir)
	defer st.Close()
	rs, _ := rules.Load("")
	e, err := New(Config{Store: st, Rules: rs, Mode: "guarded", Upstreams: map[string]string{"github": up.URL}, HoldTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()
	done := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("DELETE", srv.URL+"/github/repos/me/prod", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- 0
			return
		}
		res.Body.Close()
		done <- res.StatusCode
	}()
	other, _ := ledger.Open(dir)
	defer other.Close()
	for start := time.Now(); len(other.Approvals()) == 0 && time.Since(start) < 5*time.Second; _ = other.Refresh() {
		time.Sleep(10 * time.Millisecond)
	}
	forged := *other.Approvals()[0]
	forged.Status = "APPROVED"
	other.PutApproval(&forged)
	if status := <-done; status != 504 || reached.Load() != 0 {
		t.Fatalf("status %d, calls to the service %d", status, reached.Load())
	}
}
