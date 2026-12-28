package e2e

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
)

// Whatever cannot be fully undone must not reach the upstream without an approval.
func TestNotRestorableIsNeverSentWithoutApproval(t *testing.T) {
	var writes atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.RawQuery, "many") {
			_, _ = w.Write([]byte(`[{"id":1},{"id":2}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":1}]`))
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
	eng, err := proxy.New(proxy.Config{Store: st, Rules: rs, Mode: "guarded", HoldTimeout: 300 * time.Millisecond,
		Upstreams: map[string]string{"sendgrid": up.URL, "supabase": up.URL, "github": up.URL}})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(eng)
	defer px.Close()

	status := func(method, path, body string) int {
		req, _ := http.NewRequest(method, px.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct{ name, method, path, body string }{
		{"email", "POST", "/sendgrid/v3/mail/send", `{}`},
		{"update of several rows", "PATCH", "/supabase/rest/v1/t?q=many", `{"a":1}`},
		{"insert of several rows", "POST", "/supabase/rest/v1/t", `[{"a":1},{"a":2}]`},
		{"upsert select", "PATCH", "/supabase/rest/v1/t?q=one&select=a", `{"a":1}`},
		{"several labels", "POST", "/github/repos/o/r/issues/1/labels", `{"labels":["a","b"]}`},
	} {
		if code := status(c.method, c.path, c.body); code != 504 || writes.Load() != 0 {
			t.Errorf("%s: status %d, writes upstream %d; want held and not sent", c.name, code, writes.Load())
		}
	}
	if code := status("PATCH", "/supabase/rest/v1/t?q=one", `{"a":1}`); code != 200 || writes.Load() != 1 {
		t.Errorf("single row update is restorable: status %d, writes %d", code, writes.Load())
	}
}
