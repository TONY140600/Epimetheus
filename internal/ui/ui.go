// Package ui serves the local Web Inspector (JSON API + single-page UI).
package ui

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/report"
	"github.com/tony140600/epimetheus/internal/saga"
)

//go:embed index.html
var indexHTML []byte

// Handler returns the inspector handler. It is meant to listen on loopback only.
// When token is non-empty every state-changing request (POST) must carry it in the
// X-Epimetheus-Token header; the token is shown only on the operator's terminal.
func Handler(st *ledger.Store, token string, panel ...*Rules) http.Handler {
	mux := http.NewServeMux()
	var p *Rules
	if len(panel) > 0 {
		p = panel[0]
	}
	j := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'")
		_, _ = w.Write(indexHTML)
	})
	mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, r *http.Request) {
		_ = st.Refresh()
		type row struct {
			Run      *ledger.Run      `json:"run"`
			Branches []*ledger.Branch `json:"branches"`
			Events   int              `json:"events"`
		}
		var out []row
		for _, run := range st.Runs() {
			n := 0
			bs := st.Branches(run.ID)
			for _, b := range bs {
				n += len(st.Events(b.ID))
			}
			out = append(out, row{run, bs, n})
		}
		j(w, 200, out)
	})
	mux.HandleFunc("GET /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = st.Refresh()
		run := st.Run(r.PathValue("id"))
		if run == nil {
			j(w, 404, map[string]string{"error": "not found"})
			return
		}
		type bw struct {
			*ledger.Branch
			Events []*ledger.Event `json:"events"`
		}
		var out []bw
		for _, b := range st.Branches(run.ID) {
			out = append(out, bw{b, st.Events(b.ID)})
		}
		j(w, 200, map[string]any{"run": run, "branches": out})
	})
	mux.HandleFunc("GET /api/events/{id}", func(w http.ResponseWriter, r *http.Request) {
		ev := st.Event(r.PathValue("id"))
		if ev == nil {
			j(w, 404, map[string]string{"error": "not found"})
			return
		}
		get := func(ref string) string {
			if ref == "" {
				return ""
			}
			b, err := st.GetBlob(ref)
			if err != nil {
				return "(blob unavailable)"
			}
			if len(b) > 256<<10 {
				b = append(b[:256<<10], []byte("\n…truncated")...)
			}
			return string(b)
		}
		j(w, 200, map[string]any{"event": ev, "request": get(ev.RequestBlob), "response": get(ev.ResponseBlob), "before": get(ev.BeforeBlob)})
	})
	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, r *http.Request) {
		exe, err := os.Executable()
		if err != nil {
			exe = "epimetheus"
		}
		dir, err := filepath.Abs(st.Dir())
		if err != nil {
			dir = st.Dir()
		}
		mode, _ := os.ReadFile(filepath.Join(st.Dir(), "mode"))
		j(w, 200, map[string]any{"mode": strings.TrimSpace(string(mode)), "key_required": proxy.ApproverKeyRequired(), "can_approve": p != nil && p.KeyPath != "" && token != "",
			"approve_command": shellQuote(exe) + " approvals approve --data-dir " + shellQuote(dir)})
	})
	mux.HandleFunc("GET /api/approvals", func(w http.ResponseWriter, r *http.Request) {
		_ = st.Refresh()
		j(w, 200, st.Approvals())
	})
	mux.HandleFunc("POST /api/approvals/{id}/{verb}", func(w http.ResponseWriter, r *http.Request) {
		status := map[string]string{"approve": "APPROVED", "reject": "REJECTED"}[r.PathValue("verb")]
		if status == "" {
			j(w, 400, map[string]string{"error": "verb must be approve|reject"})
			return
		}
		if err := proxy.Decide(st, r.PathValue("id"), status, r.URL.Query().Get("reason"), "", 0); err != nil {
			j(w, 409, map[string]string{"error": err.Error()})
			return
		}
		j(w, 200, map[string]string{"status": status})
	})
	mux.HandleFunc("/api/rollback/{ref}", func(w http.ResponseWriter, r *http.Request) {
		run, br, err := st.ResolveRef(r.PathValue("ref"))
		if err != nil {
			j(w, 404, map[string]string{"error": err.Error()})
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("from"))
		only, _ := strconv.Atoi(r.URL.Query().Get("only"))
		if r.Method == http.MethodPost && st.Vault.Locked() {
			j(w, 409, map[string]string{"error": "locked: open Rules and unlock the service keys first"})
			return
		}
		rep, err := saga.Rollback(r.Context(), st, run, br, saga.Options{FromSeq: from, OnlySeq: only, Apply: r.Method == http.MethodPost})
		if err != nil {
			j(w, 500, map[string]string{"error": err.Error()})
			return
		}
		j(w, 200, rep)
	})
	mux.HandleFunc("GET /api/compare", func(w http.ResponseWriter, r *http.Request) {
		_ = st.Refresh()
		q := r.URL.Query()
		a, b := st.Branch(q.Get("a")), st.Branch(q.Get("b"))
		if a == nil || b == nil {
			j(w, 404, map[string]string{"error": "unknown branch"})
			return
		}
		j(w, 200, report.Compare(a.Name, st.History(a.ID), b.Name, st.History(b.ID), 0, 0))
	})
	mux.HandleFunc("GET /api/outbox", func(w http.ResponseWriter, r *http.Request) { _ = st.Refresh(); j(w, 200, st.Outboxes()) })
	mux.HandleFunc("POST /api/outbox/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if err := proxy.CancelOutbox(st, r.PathValue("id")); err != nil {
			j(w, 409, map[string]string{"error": err.Error()})
			return
		}
		j(w, 200, map[string]string{"status": "CANCELED"})
	})
	registerRules(mux, p, token, j)
	registerKeys(mux, st, p, token, j)
	registerApprove(mux, st, p, token, j)
	return guard(mux, token)
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// guard defends the loopback UI against DNS-rebinding and cross-site writes.
func guard(next http.Handler, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "localhost" && host != "127.0.0.1" && host != "[::1]" && host != "::1" {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost && r.Header.Get("X-Epimetheus-UI") != "1" {
			http.Error(w, "missing X-Epimetheus-UI header", http.StatusForbidden)
			return
		}
		// Reading needs the token too: the ledger holds request and response bodies.
		if token != "" && (r.Method == http.MethodPost || strings.HasPrefix(r.URL.Path, "/api/")) &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Epimetheus-Token")), []byte(token)) != 1 {
			http.Error(w, "missing or wrong X-Epimetheus-Token (open the inspector URL printed in the terminal)", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
