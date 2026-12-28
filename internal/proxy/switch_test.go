package proxy

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

// Switching a rule changes what a running proxy does.
func TestSwitchChangesRunningProxy(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":1}`)
	}))
	defer up.Close()
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rule := &rules.Rule{ID: "add", Provider: "x", Method: "POST", PathPattern: "/things", EffectClass: "REVERSIBLE_WRITE",
		Compensate: &rules.Compensate{Strategy: "http_inverse", Method: "DELETE", URLTemplate: "/things/{{res.body.id}}"}}
	builtin := *rule
	builtin.ID, builtin.PathPattern, builtin.Builtin = "other", "/others", true
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sw := rules.NewSwitches(t.TempDir(), pub)
	// "allow" must not rescue a rule that is off.
	eng, err := New(Config{Store: st, Rules: &rules.RuleSet{Rules: []*rules.Rule{rule, &builtin}, UnknownWrite: "allow"}, Switches: sw,
		Mode: "guarded", HoldTimeout: 300 * time.Millisecond, Upstreams: map[string]string{"x": up.URL}})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(eng)
	defer px.Close()
	call := func(path string) int {
		res, err := http.Post(px.URL+"/x"+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	want := func(path string, code int) {
		t.Helper()
		if got := call(path); got != code {
			t.Fatalf("%s: status %d, want %d", path, got, code)
		}
	}
	want("/things", 504) // off: held until the timeout
	want("/others", 200)
	if err := sw.Set(&builtin, false, nil); err != nil {
		t.Fatal(err)
	}
	want("/others", 504)
	if err := sw.Set(&builtin, true, priv); err != nil {
		t.Fatal(err)
	}
	want("/others", 200)
	if err := sw.Set(rule, true, priv); err != nil {
		t.Fatal(err)
	}
	want("/things", 504) // on but not verified: still asks

	// Approved while unverified: executed, and the inverse is stored.
	done := make(chan int)
	go func() { done <- call("/things") }()
	for approved := false; !approved; time.Sleep(10 * time.Millisecond) {
		for _, a := range st.Approvals() {
			if a.Status == "PENDING" {
				if err := Decide(st, a.ID, "APPROVED", "", "", 0); err != nil {
					t.Fatal(err)
				}
				approved = true
			}
		}
	}
	if code := <-done; code != 200 {
		t.Fatalf("approved call: %d", code)
	}
	_, br, _ := st.ResolveRef(st.Runs()[0].ID)
	ev := st.Events(br.ID)
	if ev[len(ev)-1].Compensation == nil {
		t.Fatal("no inverse stored")
	}
}
