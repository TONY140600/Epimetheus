package ledger

import (
	"crypto/rand"
	"encoding/json"
	"os"
)

// digest names everything an undo will do, including the MCP server command it starts.
func digest(eventID, command string, c *Compensation) string {
	b, _ := json.Marshal([]any{eventID, command, c.Strategy, c.Method, c.URL, c.Body, c.Tool, c.Args, c.HeadersRef, c.DriftURL, c.Etag})
	return SHA256Hex(b)
}

// Seal records inside the encrypted vault what the proxy intends to do.
func (v *Vault) Seal(eventID, command string, c *Compensation) error {
	ref, err := v.Put("seal", map[string]string{"h": digest(eventID, command, c)})
	c.Seal = ref
	return err
}

// Sealed reports whether the undo is still the one that was sealed.
func (v *Vault) Sealed(eventID, command string, c *Compensation) bool {
	if c.Seal == "" {
		return false
	}
	m, err := v.Get(c.Seal)
	return err == nil && m["h"] == digest(eventID, command, c)
}

// Delete forgets an entry, so that what it allowed cannot happen a second time.
func (v *Vault) Delete(ref string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.aead == nil {
		return errLocked
	}
	_ = v.load()
	if _, ok := v.data[ref]; !ok {
		return nil
	}
	delete(v.data, ref)
	plain, _ := json.Marshal(v.data)
	nonce := make([]byte, v.aead.NonceSize())
	_, _ = rand.Read(nonce)
	tmp := v.path + ".tmp"
	if err := os.WriteFile(tmp, append(nonce, v.aead.Seal(nil, nonce, plain, nil)...), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.path)
}
