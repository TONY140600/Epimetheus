package ledger

import (
	"net/http"
	"testing"
)

func TestGeminiKeyIsTreatedAsSecret(t *testing.T) {
	secret, plain := SplitHeaders(http.Header{"X-Goog-Api-Key": {"k"}})
	if len(secret) != 1 || len(plain) != 0 {
		t.Fatalf("x-goog-api-key not separated: %v %v", secret, plain)
	}
}
