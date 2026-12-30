package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

// registerKeys lets the operator unlock and add service keys from the browser.
func registerKeys(mux *http.ServeMux, st *ledger.Store, p *Rules, token string, j func(http.ResponseWriter, int, any)) {
	lim := &limiter{}
	allowed := p != nil && p.KeyPath != "" && token != ""
	mux.HandleFunc("GET /api/keys", func(w http.ResponseWriter, r *http.Request) {
		type refused struct {
			ledger.Rejection
			Advice string `json:"advice"`
		}
		rejected := []refused{}
		for _, k := range ledger.RejectedKeys(st.Dir()) {
			rejected = append(rejected, refused{k, ledger.RejectedMessage(st.Dir(), k.Service, k.Status)})
		}
		j(w, 200, map[string]any{"available": allowed, "stored": proxy.HasKeys(st.Dir()), "rejected": rejected})
	})
	mux.HandleFunc("POST /api/keys/{verb}", func(w http.ResponseWriter, r *http.Request) {
		fail := func(code int, msg string) { j(w, code, map[string]string{"error": msg}) }
		var in struct{ Name, URL, Real, Passphrase string }
		if !allowed || json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in) != nil {
			fail(403, "not available here")
			return
		}
		lim.mu.Lock()
		defer lim.mu.Unlock()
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
		clear(signer)
		lim.fails = 0
		answer := map[string]string{}
		switch r.PathValue("verb") {
		case "unlock":
		case "add":
			if in.URL == "" { // replacing a key keeps its address
				keys, err := proxy.LoadKeys(st.Dir(), in.Passphrase)
				if err != nil {
					fail(400, err.Error())
					return
				}
				in.URL = keys[in.Name].URL
			}
			if in.URL == "" {
				in.URL = proxy.DefaultUpstreams()[in.Name]
				if in.Name == "gemini" {
					in.URL = "https://generativelanguage.googleapis.com"
				}
			}
			if in.Name == "" || strings.HasPrefix(in.Name, "_") {
				fail(400, "give the service a name")
				return
			}
			fake, err := proxy.AddKey(st.Dir(), in.Passphrase, in.Name, in.URL, in.Real)
			if err != nil {
				fail(400, err.Error())
				return
			}
			answer["placeholder"] = fake
		default:
			fail(404, "unknown action")
			return
		}
		if err := proxy.Unlock(st, in.Passphrase); err != nil {
			fail(500, err.Error())
			return
		}
		j(w, 200, answer)
	})
}
