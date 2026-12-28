package proxy

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// webSocket opens a tunnel. Its messages cannot be classified or undone, so it is
// off unless the provider is listed, and in guarded mode opening it needs approval.
// Only the opening is recorded.
func (e *Engine) webSocket(w http.ResponseWriter, r *http.Request, ev *ledger.Event, br *ledger.Branch, upURL, path string) {
	provider := ev.Metadata.Provider
	ev.EffectClass = ledger.DestructiveWrite
	ev.Metadata.Reason = "websocket: messages are not inspected and cannot be undone"
	w.Header().Set("X-Epimetheus-Effect", ev.EffectClass)
	if !e.cfg.AllowWebSocket[provider] || e.cfg.Replay != nil {
		e.synthetic(w, ev, br, nil, 501, ledger.KindToolCallRejected, map[string]any{"error": "epimetheus_websocket_blocked",
			"message": "WebSocket is not enabled for this destination (--allow-websocket " + provider + "), or this is a replay"})
		return
	}
	target, err := url.Parse(upURL)
	if err != nil {
		e.synthetic(w, ev, br, nil, 400, ledger.KindToolCallFailed, map[string]any{"error": "epimetheus_bad_request"})
		return
	}
	if e.cfg.Mode == "guarded" {
		a := e.hold(r.Context(), ev, r.Method, e.sc.String(path), nil, ev.Metadata.Reason)
		if a.Status != "APPROVED" {
			code, kind := 403, ledger.KindToolCallRejected
			if a.Status != "REJECTED" {
				code, kind = 504, ledger.KindToolCallTimeout
			}
			e.synthetic(w, ev, br, nil, code, kind, map[string]any{"error": "epimetheus_websocket_not_approved", "approval_id": a.ID})
			return
		}
	}
	start := time.Now()
	record := func(status int) {
		ev.Metadata.StatusCode = status
		ev.Metadata.LatencyMS = time.Since(start).Milliseconds()
		e.commit(ev, br, nil, nil)
	}
	rp := &httputil.ReverseProxy{
		Transport: e.client.Transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL, p.Out.Host = target, ""
			for k := range p.Out.Header {
				if strings.HasPrefix(strings.ToLower(k), "x-epimetheus-") {
					p.Out.Header.Del(k)
				}
			}
		},
		ModifyResponse: func(res *http.Response) error { record(res.StatusCode); return nil },
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			e.cfg.Logf("websocket %s: %v", provider, err)
			record(502)
			writeJSON(w, 502, map[string]any{"error": "epimetheus_upstream_error"})
		},
	}
	rp.ServeHTTP(w, r)
}
