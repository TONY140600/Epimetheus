package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

func TestKeys(t *testing.T) {
	var got string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, "you sent "+got)
	})
	service, other := httptest.NewServer(handler), httptest.NewServer(handler)
	defer service.Close()
	defer other.Close()

	dir, fake := t.TempDir(), NewFakeKey()
	if err := SaveKeys(dir, "right passphrase", map[string]Key{"s": {service.URL, fake, "real-secret"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKeys(dir, "wrong"); err == nil {
		t.Fatal("wrong passphrase accepted")
	}
	keys, err := LoadKeys(dir, "right passphrase")
	if err != nil {
		t.Fatal(err)
	}
	UseKeys(keys)
	defer UseKeys(nil)
	c := &http.Client{Transport: KeyTransport(http.DefaultTransport)}
	for url, want := range map[string]string{service.URL: "Bearer real-secret", other.URL: "Bearer " + fake} {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "Bearer "+fake)
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if got != want {
			t.Errorf("%s received %q", url, got)
		}
		if strings.Contains(string(b), "real-secret") || req.Header.Get("Authorization") != "Bearer "+fake {
			t.Errorf("the real key leaked back: %s", b)
		}
	}
	h := &hider{src: io.NopCloser(iotest.OneByteReader(strings.NewReader("a KEY b KE"))), old: []byte("KEY"), new: []byte("fake")}
	if b, _ := io.ReadAll(h); string(b) != "a fake b KE" {
		t.Errorf("stream: %q", b)
	}
}
