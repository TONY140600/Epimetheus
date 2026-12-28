package ui

import (
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

func TestStateChangingRequestsNeedTheToken(t *testing.T) {
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := httptest.NewServer(Handler(st, "s3cret"))
	defer srv.Close()
	post := func(headers map[string]string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/approvals/appr_x/approve", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if c := post(map[string]string{"X-Epimetheus-UI": "1"}); c != 403 {
		t.Fatalf("UI header alone must not be enough: %d", c)
	}
	if c := post(map[string]string{"X-Epimetheus-UI": "1", "X-Epimetheus-Token": "wrong"}); c != 403 {
		t.Fatalf("wrong token: %d", c)
	}
	if c := post(map[string]string{"X-Epimetheus-UI": "1", "X-Epimetheus-Token": "s3cret"}); c == 403 {
		t.Fatalf("right token refused: %d", c)
	}
	r, err := http.Get(srv.URL + "/api/approvals")
	if err != nil || r.StatusCode != 403 {
		t.Fatalf("reads need the token: %v %v", err, r)
	}
	r.Body.Close()
}

func TestKeyModeRefusesBrowserApprove(t *testing.T) {
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	pub, _, _ := ed25519.GenerateKey(nil)
	if err := proxy.SetApproverPublicKey(base64.StdEncoding.EncodeToString(pub)); err != nil {
		t.Fatal(err)
	}
	defer proxy.SetApproverPublicKey("")
	st.PutApproval(&ledger.Approval{ID: "appr_x", Status: "PENDING"})
	st.Flush()
	srv := httptest.NewServer(Handler(st, ""))
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/approvals/appr_x/approve", nil)
	req.Header.Set("X-Epimetheus-UI", "1")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 409 || st.Approval("appr_x").Status != "PENDING" {
		t.Fatalf("browser approve must be refused: %d %s", r.StatusCode, st.Approval("appr_x").Status)
	}
}
