package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
)

func TestRejectedKey(t *testing.T) {
	const pass, real1, real2 = "right passphrase", "real-secret-one", "real-secret-two"
	status, body, zip := 200, "", false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := []byte(body + " you sent " + r.Header.Get("Authorization"))
		if body != "" {
			out = []byte(body)
		}
		if zip {
			var b bytes.Buffer
			z := gzip.NewWriter(&b)
			_, _ = z.Write(out)
			_ = z.Close()
			w.Header().Set("Content-Encoding", "gzip")
			out = b.Bytes()
		}
		w.WriteHeader(status)
		_, _ = w.Write(out)
	}))
	defer srv.Close()

	var log bytes.Buffer
	keyLog = &log
	defer func() { keyLog = os.Stderr; watched.Store(nil); UseKeys(nil) }()
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fake, err := AddKey(st.Dir(), pass, "github", srv.URL, real1)
	if err != nil {
		t.Fatal(err)
	}
	if err := Unlock(st, pass); err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: KeyTransport(srv.Client().Transport)}
	call := func() (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL, nil)
		req.Header.Set("Authorization", "Bearer "+fake)
		req.Header.Set("Accept-Encoding", "gzip") // as an agent may: the body stays compressed
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("status changed: %d, want %d", res.StatusCode, status)
		}
		return res, string(b)
	}
	alerts := func() int { return strings.Count(log.String(), "rejected (") }
	rejected := func() int { return len(ledger.RejectedKeys(st.Dir())) }

	for _, s := range []int{200, 403, 400, 500} {
		status = s
		call()
	}
	if alerts() != 0 || rejected() != 0 {
		t.Fatalf("alert without refusal: %s", log.String())
	}

	status = 401
	for range 3 {
		res, got := call()
		if got != " you sent Bearer "+fake || RejectedKey(res) == "" {
			t.Fatalf("answer: %q", got)
		}
	}
	if alerts() != 1 || rejected() != 1 {
		t.Fatalf("want one alert, log: %s", log.String())
	}
	since := ledger.RejectedKeys(st.Dir())[0].Since
	status = 403
	call()
	if rejected() != 1 || !ledger.RejectedKeys(st.Dir())[0].Since.Equal(since) {
		t.Fatal("403 changed the state")
	}

	status = 200 // works again
	call()
	if rejected() != 0 {
		t.Fatal("not cleared by a success")
	}
	status = 401
	call()
	if alerts() != 2 {
		t.Fatal("a new refusal after a success must be announced")
	}

	// Replaced while this process still holds the old key: cleared, and it stays cleared.
	if _, err := AddKey(st.Dir(), pass, "github", srv.URL, real2); err != nil {
		t.Fatal(err)
	}
	if rejected() != 0 {
		t.Fatal("not cleared by the new key")
	}
	call()
	call()
	if rejected() != 0 || alerts() != 2 || strings.Count(log.String(), "still uses the old one") != 1 {
		t.Fatalf("old key blamed on the new one: %s", log.String())
	}
	if err := Unlock(st, pass); err != nil { // the restart
		t.Fatal(err)
	}

	// Google's way of refusing a key, plain, streamed and compressed; the body is untouched.
	const google = `{"error":{"code":400,"details":[{"reason":"API_KEY_INVALID"}]}}`
	status = 400
	for _, v := range []struct {
		body string
		zip  bool
	}{{google, false}, {"[" + google + "]", false}, {google, true}} {
		body, zip = v.body, v.zip
		_, got := call()
		if zip {
			z, err := gzip.NewReader(strings.NewReader(got))
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(z)
			got = string(b)
		}
		if got != body || rejected() != 1 {
			t.Fatalf("zip=%v body %q, rejected %d", zip, got, rejected())
		}
		ForgetKey(st.Dir(), "github")
		if err := Unlock(st, pass); err != nil {
			t.Fatal(err)
		}
	}
	body, zip = `{"error":{"message":"bad field API_KEY_INVALID"}}`, false
	call()
	if rejected() != 0 {
		t.Fatal("an ordinary 400 counted")
	}

	status, body = 401, ""
	call()
	file, err := os.ReadFile(filepath.Join(st.Dir(), ledger.KeyStatusFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{real1, real2, fake} {
		if strings.Contains(log.String()+string(file), secret) {
			t.Fatalf("key in log or file: %s", secret)
		}
	}
}
