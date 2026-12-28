package proxy

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Approver keys: an ed25519 key pair. The proxy only ever holds the PUBLIC key, so there is no
// secret in its environment or memory that would let an agent forge an approval. The private key
// lives in a passphrase-encrypted file and is only decrypted by the CLI when a human approves.
var (
	approverPub    ed25519.PublicKey
	approverSigner ed25519.PrivateKey
)

const sigPrefix = "ed25519:"

// SetApproverPublicKey (base64) makes the proxy require ed25519-signed approvals. Empty disables.
func SetApproverPublicKey(b64 string) error {
	if b64 == "" {
		approverPub = nil
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return errors.New("approver public key must be a base64-encoded ed25519 public key")
	}
	approverPub = ed25519.PublicKey(raw)
	return nil
}

// SetApproverSigner installs the private key used by Decide (CLI side).
func SetApproverSigner(k ed25519.PrivateKey) { approverSigner = k }

// ApproverKeyRequired reports whether approvals must be signed with the approver key.
func ApproverKeyRequired() bool { return len(approverPub) > 0 }

// HasApproverSigner reports whether this process can sign approvals.
func HasApproverSigner() bool { return len(approverSigner) > 0 }

// DefaultApproverKeyPath is where `approvals keygen` stores the encrypted private key.
func DefaultApproverKeyPath() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "epimetheus", "approver.key")
}

// ApproverPublicKeyFromFile returns the public key stored in an approver key file, without
// decrypting the private key. It returns "" if the file is missing or not a key file.
func ApproverPublicKeyFromFile(path string) string {
	b, err := os.ReadFile(path)
	var kf keyFile
	if err != nil || json.Unmarshal(b, &kf) != nil || kf.V != 1 {
		return ""
	}
	return kf.Pub
}

const pbkdf2Iter = 600000

var kdfIterations = pbkdf2Iter // lowered in tests

// pbkdf2 is PBKDF2-HMAC-SHA256 (RFC 8018) for one 32-byte block, with the standard library only.
func pbkdf2(pass, salt []byte, iter int) []byte {
	mac := hmac.New(sha256.New, pass)
	mac.Write(salt)
	mac.Write([]byte{0, 0, 0, 1})
	u := mac.Sum(nil)
	out := append([]byte(nil), u...)
	for i := 1; i < iter; i++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(u[:0])
		for j := range out {
			out[j] ^= u[j]
		}
	}
	return out
}

type keyFile struct {
	V     int    `json:"v"`
	Pub   string `json:"public_key"`
	Iter  int    `json:"iterations"`
	Salt  string `json:"salt"`
	Nonce string `json:"nonce"`
	Data  string `json:"encrypted_private_key"`
}

// GenerateApproverKey creates a key pair and writes the private key, encrypted with the
// passphrase, to path (mode 0600). It returns the base64 public key for the proxy.
func GenerateApproverKey(path, passphrase string) (string, error) {
	if passphrase == "" {
		return "", errors.New("empty passphrase")
	}
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("%s already exists; refusing to overwrite", path)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	salt, nonce := make([]byte, 16), make([]byte, 12)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(nonce)
	blk, _ := aes.NewCipher(pbkdf2([]byte(passphrase), salt, kdfIterations))
	gcm, _ := cipher.NewGCM(blk)
	pub64 := base64.StdEncoding.EncodeToString(pub)
	kf := keyFile{V: 1, Pub: pub64, Iter: kdfIterations, Salt: base64.StdEncoding.EncodeToString(salt), Nonce: base64.StdEncoding.EncodeToString(nonce),
		Data: base64.StdEncoding.EncodeToString(gcm.Seal(nil, nonce, priv, []byte(pub64)))}
	b, _ := json.MarshalIndent(kf, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return "", err
	}
	return pub64, nil
}

// LoadApproverKey decrypts the private key stored at path.
func LoadApproverKey(path, passphrase string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var kf keyFile
	if err := json.Unmarshal(b, &kf); err != nil || kf.V != 1 {
		return nil, errors.New("not a valid approver key file")
	}
	salt, _ := base64.StdEncoding.DecodeString(kf.Salt)
	nonce, _ := base64.StdEncoding.DecodeString(kf.Nonce)
	data, _ := base64.StdEncoding.DecodeString(kf.Data)
	if kf.Iter < 100000 || len(nonce) != 12 {
		return nil, errors.New("invalid key file parameters")
	}
	blk, _ := aes.NewCipher(pbkdf2([]byte(passphrase), salt, kf.Iter))
	gcm, _ := cipher.NewGCM(blk)
	priv, err := gcm.Open(nil, nonce, data, []byte(kf.Pub))
	if err != nil || len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("wrong passphrase or corrupted key file")
	}
	if !bytes.Equal(priv[32:], mustDecode(kf.Pub)) {
		return nil, errors.New("key file public key mismatch")
	}
	return ed25519.PrivateKey(priv), nil
}

func mustDecode(s string) []byte { b, _ := base64.StdEncoding.DecodeString(s); return b }
