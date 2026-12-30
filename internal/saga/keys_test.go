package saga

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

func TestUndoSaysTheKeyWasRejected(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fake, err := proxy.AddKey(st.Dir(), "right passphrase", "github", srv.URL, "real-secret-one")
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Unlock(st, "right passphrase"); err != nil {
		t.Fatal(err)
	}
	defer proxy.UseKeys(nil)
	ref, err := st.Vault.Put("github", map[string]string{"Authorization": "Bearer " + fake})
	if err != nil {
		t.Fatal(err)
	}
	run, br := &ledger.Run{ID: "r"}, &ledger.Branch{ID: "b", RunID: "r"}
	ev := &ledger.Event{EventID: "e", RunID: "r", BranchID: "b", Seq: 1, TimestampVirtual: time.Now(),
		Compensation: &ledger.Compensation{CompID: "c", Method: "DELETE", URL: srv.URL, HeadersRef: ref, Status: "READY"}}
	if err := st.Vault.Seal(ev.EventID, "", ev.Compensation); err != nil {
		t.Fatal(err)
	}
	st.PutEvent(ev)
	rep, err := Rollback(context.Background(), st, run, br, Options{Apply: true,
		Client: &http.Client{Transport: proxy.KeyTransport(srv.Client().Transport)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Items) != 1 || rep.Items[0].Status != StFailed || !strings.Contains(rep.Items[0].Detail, `key "github" rejected (401)`) {
		t.Fatalf("report: %+v", rep.Items)
	}
}
