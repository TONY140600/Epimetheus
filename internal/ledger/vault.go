package ledger

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Vault is an AES-256-GCM encrypted local credential store. Ledger events only
// ever contain vault:// references, never raw secrets.
//
// The key comes from EPIMETHEUS_VAULT_KEY (recommended in production) or from an
// auto-generated 0600 key file next to the vault (developer convenience).
type Vault struct {
	mu   sync.Mutex
	path string
	aead cipher.AEAD
	data map[string]map[string]string
}

func OpenVault(dir string) (*Vault, error) {
	// The key file was moved into the encrypted keys: stay locked until Unlock.
	if _, err := os.Stat(filepath.Join(dir, LockedMarker)); err == nil && os.Getenv("EPIMETHEUS_VAULT_KEY") == "" {
		return &Vault{path: filepath.Join(dir, "vault.enc"), data: map[string]map[string]string{}}, nil
	}
	var key [32]byte
	if p := os.Getenv("EPIMETHEUS_VAULT_KEY"); p != "" {
		key = sha256.Sum256([]byte(p))
	} else {
		kp := filepath.Join(dir, "vault.key")
		b, err := os.ReadFile(kp)
		if err != nil {
			b = make([]byte, 32)
			_, _ = rand.Read(b)
			if err := os.WriteFile(kp, b, 0o600); err != nil {
				return nil, err
			}
		}
		key = sha256.Sum256(b)
	}
	blk, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	v := &Vault{path: filepath.Join(dir, "vault.enc"), aead: aead, data: map[string]map[string]string{}}
	return v, v.load()
}

// LockedMarker says that the vault key is no longer a file of the data directory.
const LockedMarker = "vault.locked"

var errLocked = errors.New("vault: locked, the passphrase is needed")

// Locked reports whether the vault still needs its key.
func (v *Vault) Locked() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.aead == nil
}

// Unlock opens a locked vault with the content of the former key file.
func (v *Vault) Unlock(raw []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.aead != nil {
		return nil
	}
	key := sha256.Sum256(raw)
	blk, err := aes.NewCipher(key[:])
	if err != nil {
		return err
	}
	if v.aead, err = cipher.NewGCM(blk); err != nil {
		return err
	}
	if err = v.load(); err != nil {
		v.aead = nil
	}
	return err
}

func (v *Vault) load() error {
	if v.aead == nil {
		return errLocked
	}
	raw, err := os.ReadFile(v.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	ns := v.aead.NonceSize()
	if len(raw) < ns {
		return errors.New("vault: corrupt file")
	}
	plain, err := v.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return errors.New("vault: cannot decrypt (wrong EPIMETHEUS_VAULT_KEY?)")
	}
	return json.Unmarshal(plain, &v.data)
}

// Put stores a header set and returns its vault:// reference (content-addressed).
func (v *Vault) Put(provider string, headers map[string]string) (string, error) {
	b, _ := json.Marshal(headers)
	ref := "vault://" + provider + "_" + SHA256Hex(b)[:10]
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.aead == nil {
		return "", errLocked
	}
	if _, ok := v.data[ref]; ok {
		return ref, nil
	}
	_ = v.load() // pick up writes from other processes before rewriting the file
	if _, ok := v.data[ref]; ok {
		return ref, nil
	}
	v.data[ref] = headers
	plain, _ := json.Marshal(v.data)
	nonce := make([]byte, v.aead.NonceSize())
	_, _ = rand.Read(nonce)
	out := append(nonce, v.aead.Seal(nil, nonce, plain, nil)...)
	tmp := v.path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return "", err
	}
	return ref, os.Rename(tmp, v.path)
}

// Get resolves a vault reference.
func (v *Vault) Get(ref string) (map[string]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if h, ok := v.data[ref]; ok {
		return h, nil
	}
	if err := v.load(); err != nil {
		return nil, err
	}
	if h, ok := v.data[ref]; ok {
		return h, nil
	}
	return nil, errors.New("vault: unknown reference " + ref)
}
