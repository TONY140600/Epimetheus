package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTicketWorksOnce(t *testing.T) {
	h := WithTicket(http.NotFoundHandler(), "tok", "code")
	for i, want := range []int{200, 403} {
		r := httptest.NewRequest("POST", "/api/ticket", strings.NewReader("code"))
		r.Header.Set("X-Epimetheus-UI", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("use %d: %d", i+1, w.Code)
		}
	}
}
