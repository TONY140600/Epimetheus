package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

// The upstream must receive the same resource the client asked for.
func TestPathIsForwardedUnchanged(t *testing.T) {
	var got string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.RequestURI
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
	eng, err := New(Config{Store: st, Rules: rs, Mode: "live", Upstreams: map[string]string{"x": up.URL}})
	if err != nil {
		t.Fatal(err)
	}
	px := httptest.NewServer(eng)
	defer px.Close()
	for in, want := range map[string]string{
		"/files/a%23b":          "/files/a%23b",
		"/files/a%3Fb":          "/files/a%3Fb",
		"/files/a%2Fb":          "/files/a%2Fb",
		"/files/a%252Fb":        "/files/a%252Fb",
		"/files/my%20doc":       "/files/my%20doc",
		"/files/%61%2f":         "/files/a%2F",
		"/rows?id=eq.a%23b&x=1": "/rows?id=eq.a%23b&x=1",
	} {
		got = ""
		req, _ := http.NewRequest("DELETE", px.URL+"/x"+in, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if got != want {
			t.Errorf("%s: upstream got %q, want %q", in, got, want)
		}
	}
	// Dot segments never reach the upstream; dots inside a name are fine.
	for in, want := range map[string]int{
		"/a/../b": 400, "/a/./b": 400, "/a/..": 400, "/a/%2e%2e/b": 400, "/a/.%2E/b": 400,
		"/a%2F..%2Fb": 400, "/a/..%5Cb": 400,
		"/compare/main...dev": 200, "/.github/x": 200, "/a/..b": 200,
	} {
		got = ""
		req, _ := http.NewRequest("DELETE", px.URL+"/x"+in, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want || (want == 400 && got != "") {
			t.Errorf("%s: status %d, upstream %q, want %d", in, res.StatusCode, got, want)
		}
	}
}
