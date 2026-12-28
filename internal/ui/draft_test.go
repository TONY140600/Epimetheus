package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

func TestDraftEndpointGuards(t *testing.T) {
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	calls := 0
	p := &Rules{Set: &rules.RuleSet{}, Draft: func(DraftRequest) (string, *rules.RuleSet, error) {
		calls++
		return "ok", nil, nil
	}}
	h := Handler(st, "tok", p)
	post := func(token, spec string) int {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/draft", strings.NewReader(`{"name":"a","spec":"`+spec+`"}`))
		r.Header.Set("X-Epimetheus-UI", "1")
		r.Header.Set("X-Epimetheus-Token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := post("wrong", "https://x/s.json"); c != 403 {
		t.Errorf("wrong token: %d", c)
	}
	if c := post("tok", "/etc/passwd"); c != 400 {
		t.Errorf("local file: %d", c)
	}
	if c := post("tok", "https://x/s.json"); c != 200 || calls != 1 {
		t.Errorf("valid request: %d, %d calls", c, calls)
	}
}
