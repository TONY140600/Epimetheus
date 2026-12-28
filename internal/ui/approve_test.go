package ui

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

func TestDecideFromBrowser(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "approver.key")
	pub, err := proxy.GenerateApproverKey(keyPath, "a long passphrase")
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.SetApproverPublicKey(pub); err != nil {
		t.Fatal(err)
	}
	defer proxy.SetApproverPublicKey("")
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"yes", "no"} {
		st.PutApproval(&ledger.Approval{ID: id, Status: "PENDING", CreatedAt: time.Now()})
	}
	h := Handler(st, "tok", &Rules{Set: nil, KeyPath: keyPath})
	post := func(path, body string) int {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, strings.NewReader(body))
		r.Header.Set("X-Epimetheus-UI", "1")
		r.Header.Set("X-Epimetheus-Token", "tok")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := post("/api/approvals/no/reject", ""); c != 200 || st.Approval("no").Status != "REJECTED" {
		t.Errorf("reject needs no passphrase: %d", c)
	}
	if c := post("/api/sign/yes", `{"passphrase":"wrong"}`); c != 403 || st.Approval("yes").Status != "PENDING" {
		t.Errorf("wrong passphrase: %d", c)
	}
	if c := post("/api/sign/yes", `{"passphrase":"a long passphrase"}`); c != 200 {
		t.Fatalf("approve: %d", c)
	}
	if a := st.Approval("yes"); a.Status != "APPROVED" || !proxy.DecisionTrusted(a) || proxy.HasApproverSigner() {
		t.Error("must be signed, and the signer dropped")
	}
}
