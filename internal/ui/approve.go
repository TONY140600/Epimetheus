package ui

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

// registerApprove lets the operator approve from the inspector started by `epimetheus ui`.
// The passphrase opens the approver key for this one decision; it is not kept.
func registerApprove(mux *http.ServeMux, st *ledger.Store, p *Rules, token string, j func(http.ResponseWriter, int, any)) {
	lim := &limiter{}
	var one sync.Mutex // the signer is process-wide: one signature at a time
	mux.HandleFunc("POST /api/sign/{id}", func(w http.ResponseWriter, r *http.Request) {
		fail := func(code int, msg string) { j(w, code, map[string]string{"error": msg}) }
		var in struct{ Passphrase string }
		if p == nil || p.KeyPath == "" || token == "" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
			fail(403, "this inspector cannot approve")
			return
		}
		one.Lock()
		defer one.Unlock()
		if time.Now().Before(lim.until) {
			fail(429, "too many wrong passphrases: wait and try again")
			return
		}
		signer, err := proxy.LoadApproverKey(p.KeyPath, in.Passphrase)
		if err != nil {
			lim.failed(time.Now())
			fail(403, err.Error())
			return
		}
		lim.fails = 0
		proxy.SetApproverSigner(signer)
		defer func() {
			proxy.SetApproverSigner(nil)
			clear(signer)
		}()
		if err := proxy.Decide(st, r.PathValue("id"), "APPROVED", "", "", 0); err != nil {
			fail(409, err.Error())
			return
		}
		j(w, 200, map[string]string{"status": "APPROVED"})
	})
}
