package ui

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
)

// WithTicket returns a code that buys the token once, within a minute. The browser is opened
// with the code: a command line is visible to every process of the user, the token must not be.
func WithTicket(next http.Handler, token, ticket string) http.Handler {
	var mu sync.Mutex
	until := time.Now().Add(time.Minute)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/ticket" {
			next.ServeHTTP(w, r)
			return
		}
		got, _ := io.ReadAll(io.LimitReader(r.Body, 128))
		mu.Lock()
		defer mu.Unlock()
		if ticket == "" || r.Header.Get("X-Epimetheus-UI") != "1" || time.Now().After(until) || subtle.ConstantTimeCompare(got, []byte(ticket)) != 1 {
			http.Error(w, "this link was already used or has expired", http.StatusForbidden)
			return
		}
		ticket = ""
		_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
	})
}
