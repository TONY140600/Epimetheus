package proxy

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// KeysFile holds the real service keys, encrypted with a passphrase.
const KeysFile = "keys.enc"

// Key is one service credential. The agent only ever gets Fake.
type Key struct {
	URL  string `json:"url"` // the only destination Real may be sent to
	Fake string `json:"fake"`
	Real string `json:"real"`
}

type sealed struct {
	V                 int
	Salt, Nonce, Data []byte
}

// NewFakeKey returns a placeholder that is worthless at the service.
func NewFakeKey() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "epi_" + hex.EncodeToString(b)
}

func gcmFor(passphrase string, salt []byte) cipher.AEAD {
	blk, _ := aes.NewCipher(pbkdf2([]byte(passphrase), salt, kdfIterations))
	g, _ := cipher.NewGCM(blk)
	return g
}

// HasKeys reports whether the data directory holds encrypted keys.
func HasKeys(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, KeysFile))
	return !errors.Is(err, fs.ErrNotExist)
}

// LoadKeys opens the keys of a data directory. No file means no keys.
func LoadKeys(dir, passphrase string) (map[string]Key, error) {
	keys := map[string]Key{}
	b, err := os.ReadFile(filepath.Join(dir, KeysFile))
	if errors.Is(err, fs.ErrNotExist) {
		return keys, nil
	}
	if err != nil {
		return nil, err
	}
	var s sealed
	if json.Unmarshal(b, &s) != nil || s.V != 1 || len(s.Nonce) != 12 {
		return nil, errors.New("the keys file is damaged")
	}
	plain, err := gcmFor(passphrase, s.Salt).Open(nil, s.Nonce, s.Data, []byte(KeysFile))
	if err != nil {
		return nil, errors.New("wrong passphrase or damaged keys file")
	}
	return keys, json.Unmarshal(plain, &keys)
}

// SaveKeys encrypts and writes the keys.
func SaveKeys(dir, passphrase string, keys map[string]Key) error {
	plain, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	s := sealed{V: 1, Salt: make([]byte, 16), Nonce: make([]byte, 12)}
	_, _ = rand.Read(s.Salt)
	_, _ = rand.Read(s.Nonce)
	s.Data = gcmFor(passphrase, s.Salt).Seal(nil, s.Nonce, plain, []byte(KeysFile))
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, KeysFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, KeysFile))
}

// opened are the keys of this process, in memory only. Set once, before serving.
var opened atomic.Pointer[map[string]Key]

// UseKeys makes the keys available to every later outgoing call.
func UseKeys(k map[string]Key) { opened.Store(&k) }

func current() map[string]Key {
	if p := opened.Load(); p != nil {
		return *p
	}
	return nil
}

// vaultEntry keeps the former vault.key among the encrypted keys. It has no URL, so it is never sent.
const vaultEntry = "_vault"

// Unlock opens the stored keys and, with them, the vault.
func Unlock(st *ledger.Store, passphrase string) error {
	gens := ledger.KeyGenerations(st.Dir()) // read first: a key replaced meanwhile is not blamed
	keys, err := LoadKeys(st.Dir(), passphrase)
	if err != nil {
		return err
	}
	if k, ok := keys[vaultEntry]; ok {
		raw, err := base64.StdEncoding.DecodeString(k.Real)
		if err != nil {
			return err
		}
		if err := st.Vault.Unlock(raw); err != nil {
			return err
		}
	}
	watchKeys(st.Dir(), gens)
	UseKeys(keys)
	return nil
}

// AddKey stores or replaces the key of a service and returns its placeholder. On the first use
// it also moves vault.key into the encrypted file.
func AddKey(dir, passphrase, name, base, real string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("the address of the service must start with https://")
	}
	if real = strings.TrimSpace(real); len(real) < 8 || strings.ContainsAny(real, " \r\n") || strings.HasPrefix(real, "epi_") {
		return "", errors.New("that does not look like a real key")
	}
	keys, err := LoadKeys(dir, passphrase)
	if err != nil {
		return "", err
	}
	k := Key{URL: base, Fake: NewFakeKey(), Real: real}
	if old, ok := keys[name]; ok {
		k.Fake = old.Fake // the agent keeps working when the real key is replaced
	}
	keys[name] = k
	if err := protect(dir, passphrase, keys); err != nil {
		return "", err
	}
	keyReplaced(dir, name)
	return k.Fake, nil
}

// KeyTransport puts a real key in place of its placeholder as the request leaves, only for
// the destination of that key. Ledger and vault only ever see the placeholder.
func KeyTransport(next http.RoundTripper) http.RoundTripper { return keyTransport{next} }

type keyTransport struct{ next http.RoundTripper }

func (t keyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var used []usedKey
	out := req
	for service, k := range current() {
		if service == vaultEntry {
			continue
		}
		u, err := url.Parse(k.URL)
		if err != nil || u.Scheme != req.URL.Scheme || !strings.EqualFold(u.Host, req.URL.Host) {
			continue
		}
		found := false
		clone := func() {
			if out == req {
				out = req.Clone(req.Context())
			}
			found = true
		}
		if strings.Contains(req.URL.RawQuery, k.Fake) {
			clone()
			out.URL.RawQuery = strings.ReplaceAll(out.URL.RawQuery, k.Fake, url.QueryEscape(k.Real))
		}
		for name, values := range req.Header {
			for i, v := range values {
				if b64, ok := strings.CutPrefix(v, "Basic "); ok {
					if d, err := base64.StdEncoding.DecodeString(b64); err == nil && bytes.Contains(d, []byte(k.Fake)) {
						clone()
						out.Header[name][i] = "Basic " + base64.StdEncoding.EncodeToString(bytes.ReplaceAll(d, []byte(k.Fake), []byte(k.Real)))
					}
				} else if strings.Contains(v, k.Fake) {
					clone()
					out.Header[name][i] = strings.ReplaceAll(out.Header[name][i], k.Fake, k.Real)
				}
			}
		}
		if found {
			used = append(used, usedKey{service, k})
		}
	}
	res, err := t.next.RoundTrip(out)
	if err != nil || len(used) == 0 {
		return res, err
	}
	refused := observe(res, used) // before the body is wrapped: it may have to be peeked at
	if res.StatusCode == http.StatusSwitchingProtocols {
		return res, nil
	}
	// Should the service repeat the key, the agent and the ledger get the placeholder.
	for _, k := range used {
		for _, values := range res.Header {
			for i := range values {
				values[i] = strings.ReplaceAll(values[i], k.Real, k.Fake)
			}
		}
		res.Body = &hider{src: res.Body, old: []byte(k.Real), new: []byte(k.Fake)}
	}
	res.ContentLength = -1
	res.Header.Del("Content-Length")
	if refused != "" {
		res.Body = rejectedBody{res.Body, refused}
	}
	return res, nil
}

// hider replaces old with new in a stream, also across two reads.
type hider struct {
	src      io.ReadCloser
	old, new []byte
	in, out  []byte
	err      error
}

func (h *hider) Read(p []byte) (int, error) {
	for len(h.out) == 0 {
		if h.err != nil {
			return 0, h.err
		}
		buf := make([]byte, 32<<10)
		n, err := h.src.Read(buf)
		h.in, h.err = append(h.in, buf[:n]...), err
		h.in = bytes.ReplaceAll(h.in, h.old, h.new)
		keep := 0
		if err == nil { // hold back only a tail that could be the start of the key
			for i := min(len(h.old)-1, len(h.in)); i > 0; i-- {
				if bytes.HasSuffix(h.in, h.old[:i]) {
					keep = i
					break
				}
			}
		}
		h.out, h.in = h.in[:len(h.in)-keep], append([]byte(nil), h.in[len(h.in)-keep:]...)
	}
	n := copy(p, h.out)
	h.out = h.out[n:]
	return n, nil
}

func (h *hider) Close() error { return h.src.Close() }

// ProtectVault moves vault.key into the encrypted file, without adding any service key.
func ProtectVault(dir, passphrase string) error {
	keys, err := LoadKeys(dir, passphrase)
	if err != nil {
		return err
	}
	return protect(dir, passphrase, keys)
}

func protect(dir, passphrase string, keys map[string]Key) error {
	keyFile := filepath.Join(dir, "vault.key")
	if os.Getenv("EPIMETHEUS_VAULT_KEY") == "" {
		if _, ok := keys[vaultEntry]; !ok {
			raw, err := os.ReadFile(keyFile)
			if errors.Is(err, fs.ErrNotExist) {
				if _, err := os.Stat(filepath.Join(dir, "vault.enc")); err == nil {
					return errors.New("vault.enc exists but vault.key is missing: restore it first")
				}
				raw = make([]byte, 32)
				_, _ = rand.Read(raw)
			} else if err != nil {
				return err
			}
			keys[vaultEntry] = Key{Real: base64.StdEncoding.EncodeToString(raw)}
		}
	}
	// Order matters: the key is safe in keys.enc before the file goes away.
	if err := SaveKeys(dir, passphrase, keys); err != nil {
		return err
	}
	if _, ok := keys[vaultEntry]; ok {
		if err := os.WriteFile(filepath.Join(dir, ledger.LockedMarker), nil, 0o600); err != nil {
			return err
		}
		if err := os.Remove(keyFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
