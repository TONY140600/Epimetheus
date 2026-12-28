package ui

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
)

func TestRulesPage(t *testing.T) {
	dir := t.TempDir()
	st, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key := filepath.Join(dir, "k")
	pub, err := proxy.GenerateApproverKey(key, "correct-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(pub)
	rs, _ := rules.LoadBuiltin()
	sw := rules.NewSwitches(dir, ed25519.PublicKey(raw))
	srv := httptest.NewServer(Handler(st, "tok", &Rules{Set: rs, Switches: sw, KeyPath: key, Pub: pub}))
	defer srv.Close()

	var id = "supabase/postgrest_update"
	var rule *rules.Rule
	for _, r := range rs.Rules {
		if r.Key() == id {
			rule = r
		}
	}
	post := func(verb, pass, token string) int {
		b, _ := json.Marshal(map[string]string{"key": id, "hash": rule.Hash(), "passphrase": pass})
		req, _ := http.NewRequest("POST", srv.URL+"/api/rules/"+verb, strings.NewReader(string(b)))
		req.Header.Set("X-Epimetheus-UI", "1")
		req.Header.Set("X-Epimetheus-Token", token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	want := func(got, code int, state string) {
		t.Helper()
		if got != code || sw.Status(rule) != state {
			t.Fatalf("got %d %q, want %d %q", got, sw.Status(rule), code, state)
		}
	}
	want(post("disable", "", "wrong"), 403, rules.StatusOn)
	want(post("disable", "", "tok"), 200, rules.StatusOff)
	want(post("enable", "correct-passphrase", ""), 403, rules.StatusOff)
	want(post("enable", "bad", "tok"), 403, rules.StatusOff)
	want(post("enable", "correct-passphrase", "tok"), 200, rules.StatusOn)
	post("disable", "", "tok")
	for range freeTries {
		post("enable", "bad", "tok")
	}
	want(post("enable", "correct-passphrase", "tok"), 429, rules.StatusOff)

	// The inspector inside the proxy has no key: it can only switch off.
	inside := httptest.NewServer(Handler(st, "tok", &Rules{Set: rs, Switches: sw}))
	defer inside.Close()
	srv = inside
	want(post("enable", "correct-passphrase", "tok"), 403, rules.StatusOff)
}
