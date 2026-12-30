package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// Refused service keys are noticed and reported. The answer of the service is never changed
// and nothing is retried.

type usedKey struct {
	service string
	Key
}

// keyWatch is where refusals are recorded, and which generation of each key this process holds.
type keyWatch struct {
	dir   string
	gens  map[string]int
	stale sync.Map // services already reported as needing a restart
}

var (
	watched atomic.Pointer[keyWatch]
	keyLog  io.Writer = os.Stderr
)

func watchKeys(dir string, gens map[string]int) { watched.Store(&keyWatch{dir: dir, gens: gens}) }

func keyReplaced(dir, service string) {
	if err := ledger.KeyReplaced(dir, service); err != nil {
		fmt.Fprintln(keyLog, "epimetheus: the state of the keys could not be saved:", err)
	}
}

// ForgetKey clears the refusal of a removed key.
func ForgetKey(dir, service string) { keyReplaced(dir, service) }

// observe records what the answer says about the keys that were put in the request.
// It returns the advice to show if they were refused.
func observe(res *http.Response, used []usedKey) (advice string) {
	w := watched.Load()
	if w == nil {
		return ""
	}
	refused := res.StatusCode == http.StatusUnauthorized ||
		res.StatusCode == http.StatusBadRequest && invalidGoogleKey(res)
	accepted := res.StatusCode/100 == 2 || res.StatusCode == http.StatusSwitchingProtocols
	for _, k := range used {
		var err error
		switch {
		case refused:
			var first, current bool
			first, current, err = ledger.KeyRejected(w.dir, k.service, w.gens[k.service], res.StatusCode)
			advice = ledger.RejectedMessage(w.dir, k.service, res.StatusCode)
			if first {
				fmt.Fprintln(keyLog, "epimetheus: "+advice)
			} else if !current && err == nil {
				if _, told := w.stale.LoadOrStore(k.service, true); !told {
					fmt.Fprintf(keyLog, "epimetheus: the key of %q was replaced, but this process still uses the old one: restart the proxy\n", k.service)
				}
			}
		case accepted:
			err = ledger.KeyAccepted(w.dir, k.service, w.gens[k.service])
		}
		if err != nil {
			fmt.Fprintln(keyLog, "epimetheus: the state of the keys could not be saved:", err)
		}
	}
	return advice
}

// invalidGoogleKey reports the way Gemini and other Google APIs refuse a key: status 400 with
// reason API_KEY_INVALID. It peeks at the body and leaves it as it was.
func invalidGoogleKey(res *http.Response) bool {
	head, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	rest := res.Body
	if err != nil {
		rest = io.NopCloser(errReader{err})
	}
	res.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), rest), res.Body}

	if strings.EqualFold(res.Header.Get("Content-Encoding"), "gzip") {
		z, err := gzip.NewReader(bytes.NewReader(head))
		if err != nil {
			return false
		}
		head, _ = io.ReadAll(io.LimitReader(z, 64<<10))
	}
	type answer struct {
		Error struct {
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	var all []answer // streaming endpoints wrap the error in an array
	if json.Unmarshal(head, &all) != nil {
		var one answer
		if json.Unmarshal(head, &one) != nil {
			return false
		}
		all = []answer{one}
	}
	for _, a := range all {
		for _, d := range a.Error.Details {
			if d.Reason == "API_KEY_INVALID" {
				return true
			}
		}
	}
	return false
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// rejectedBody carries the advice to the caller without touching the answer.
type rejectedBody struct {
	io.ReadCloser
	advice string
}

// RejectedKey returns what to do if this answer refused a service key, else "".
func RejectedKey(res *http.Response) string {
	b, _ := res.Body.(rejectedBody)
	return b.advice
}
