package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

// The Supabase apikey must go to the vault, so that undo can authenticate.
func TestSupabaseAPIKeyIsVaulted(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `[{"id":1,"name":"a"}]`)
	}))
	defer up.Close()
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs, err := rules.Load("")
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(Config{Store: st, Rules: rs, Mode: "guarded", Upstreams: map[string]string{"supabase": up.URL}})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(eng)
	defer px.Close()
	req, _ := http.NewRequest("PATCH", px.URL+"/supabase/rest/v1/items?id=eq.1", strings.NewReader(`{"name":"b"}`))
	req.Header.Set("apikey", "secret-key")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	runs := st.Runs()
	_, br, err := st.ResolveRef(runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	ev := st.Events(br.ID)[0]
	if ev.Compensation == nil || ev.Compensation.HeadersRef == "" {
		t.Fatalf("no undo credentials: %d %+v", res.StatusCode, ev.Compensation)
	}
	// Only the changed column goes back: Postgres refuses to rewrite a GENERATED ALWAYS id.
	if ev.Compensation.Body != `{"name":"a"}` {
		t.Errorf("undo body: %s", ev.Compensation.Body)
	}
	h, err := st.Vault.Get(ev.Compensation.HeadersRef)
	if err != nil || h["Apikey"] != "secret-key" {
		t.Fatalf("apikey not vaulted: %v %v", h, err)
	}
}

// A Supabase DELETE waits for a human; once approved, the inverse is still stored.
func TestSupabaseDeleteNeedsApproval(t *testing.T) {
	var deletes atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			deletes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `[{"id":1,"name":"a"}]`)
	}))
	defer up.Close()
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs, err := rules.Load("")
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(Config{Store: st, Rules: rs, Mode: "guarded", HoldTimeout: 2 * time.Second,
		Upstreams: map[string]string{"supabase": up.URL}})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(eng)
	defer px.Close()
	del := func() int {
		req, _ := http.NewRequest("DELETE", px.URL+"/supabase/rest/v1/items?id=eq.1", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := del(); code != 504 || deletes.Load() != 0 {
		t.Fatalf("without approval: %d, %d deletes sent", code, deletes.Load())
	}

	done := make(chan int)
	go func() { done <- del() }()
	for approved, end := false, time.Now().Add(time.Second); !approved && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		for _, a := range st.Approvals() {
			if a.Status == "PENDING" {
				a.Status = "APPROVED"
				st.PutApproval(a)
				approved = true
			}
		}
	}
	if code := <-done; code != 200 || deletes.Load() != 1 {
		t.Fatalf("approved: %d, %d deletes sent", code, deletes.Load())
	}
	_, br, err := st.ResolveRef(st.Runs()[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	events := st.Events(br.ID)
	if c := events[len(events)-1].Compensation; c == nil || c.Method != "POST" {
		t.Fatalf("no inverse stored: %+v", c)
	}
}
