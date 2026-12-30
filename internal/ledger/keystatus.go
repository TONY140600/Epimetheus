package ledger

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// KeyStatusFile records which services refused their key. It never holds a key or anything
// derived from one, and is plain so that every process on the data folder can read it.
const KeyStatusFile = "key_status.json"

// keyStatus is the state of one service. Status 0 means the key is not refused.
type keyStatus struct {
	Gen    int       `json:"gen"` // grows each time the key is replaced or removed
	Status int       `json:"status,omitempty"`
	Since  time.Time `json:"since"` // first refusal, while Status is set
}

// Rejection is a service that refused its key and has not accepted it since.
type Rejection struct {
	Service string    `json:"service"`
	Status  int       `json:"status"`
	Since   time.Time `json:"since"`
}

func readKeyStatus(dir string) map[string]keyStatus {
	m := map[string]keyStatus{}
	if b, err := os.ReadFile(filepath.Join(dir, KeyStatusFile)); err == nil && json.Unmarshal(b, &m) != nil {
		return map[string]keyStatus{} // damaged: it is only advice, start again
	}
	return m
}

// updateKeyStatus changes the file under a lock. change reports whether there is anything to write.
func updateKeyStatus(dir string, change func(map[string]keyStatus) bool) error {
	// Without the lock (for example a file owned by the container user) still write.
	if l, err := os.OpenFile(filepath.Join(dir, KeyStatusFile+".lock"), os.O_RDWR|os.O_CREATE, 0o600); err == nil {
		defer l.Close()
		if lockFile(l) == nil {
			defer func() { _ = unlockFile(l) }()
		}
	}
	m := readKeyStatus(dir)
	if !change(m) {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, KeyStatusFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // nothing left to remove after the rename
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, KeyStatusFile))
}

// KeyGenerations returns the current generation of each service's key.
func KeyGenerations(dir string) map[string]int {
	out := map[string]int{}
	for name, s := range readKeyStatus(dir) {
		out[name] = s.Gen
	}
	return out
}

// KeyReplaced forgets the refusal of a key that was replaced or removed.
func KeyReplaced(dir, service string) error {
	return updateKeyStatus(dir, func(m map[string]keyStatus) bool {
		m[service] = keyStatus{Gen: m[service].Gen + 1}
		return true
	})
}

// KeyRejected records a refusal of the key of generation gen. first is true only when the
// service goes from accepted to refused. current is false if the key was replaced meanwhile.
func KeyRejected(dir, service string, gen, status int) (first, current bool, err error) {
	err = updateKeyStatus(dir, func(m map[string]keyStatus) bool {
		s := m[service]
		current = s.Gen == gen
		first = current && s.Status == 0
		if first {
			m[service] = keyStatus{Gen: gen, Status: status, Since: time.Now().UTC()}
		}
		return first
	})
	return first, current, err
}

// KeyAccepted clears a refusal once the same key works again.
func KeyAccepted(dir, service string, gen int) error {
	if s := readKeyStatus(dir)[service]; s.Gen != gen || s.Status == 0 {
		return nil // the usual case: no lock, no write
	}
	return updateKeyStatus(dir, func(m map[string]keyStatus) bool {
		s := m[service]
		if s.Gen != gen || s.Status == 0 {
			return false
		}
		m[service] = keyStatus{Gen: gen}
		return true
	})
}

// RejectedKeys lists the refused keys, by service name.
func RejectedKeys(dir string) []Rejection {
	out := []Rejection{}
	for name, s := range readKeyStatus(dir) {
		if s.Status != 0 {
			out = append(out, Rejection{name, s.Status, s.Since})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Service < out[j].Service })
	return out
}

// RejectedMessage says what to do about a refused key. The service name is filtered, because
// it ends up in logs and notifications and the data folder could have been edited.
func RejectedMessage(dir, service string, status int) string {
	name := []rune(service)
	for i, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			name[i] = '?'
		}
	}
	data, after := quoteArg(dir), "restart the proxy"
	if abs, err := filepath.Abs(dir); err == nil {
		data = quoteArg(abs)
	}
	if mode, _ := os.ReadFile(filepath.Join(dir, "mode")); string(mode) == "docker\n" {
		// Inside the container the folder has another path than on the host.
		data, after = "SETUP/epimetheus-data", "run `docker compose restart` in SETUP, then `epimetheus unlock --setup SETUP`"
	}
	return fmt.Sprintf("key %q rejected (%d): check whether it expired or was revoked. Replace it with `epimetheus keys add %s --data-dir %s`, then %s",
		string(name), status, string(name), data, after)
}

func quoteArg(s string) string {
	if !strings.ContainsAny(s, " '\"$\\&;()") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
