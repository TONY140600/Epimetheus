package rules

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// StateFile is the file in the data directory that says which rules are on.
const StateFile = "rules-state.json"

// Status of a rule.
const (
	StatusFixed      = "always on"        // it only restricts, or is a built-in read: no switch
	StatusOff        = "off"              // writes matching it wait for approval
	StatusUnverified = "on, not verified" // writes wait for approval, the inverse is stored
	StatusOn         = "on"               // the rule applies as written
)

type switchEntry struct {
	Hash     string `json:"rule_hash"`
	Enabled  bool   `json:"enabled"`
	Verified bool   `json:"verified"`
	Version  int64  `json:"version"`
	Sig      string `json:"signature,omitempty"`
	// Proof signs rule name and content after a successful trial; it survives switching off.
	Proof string `json:"proof,omitempty"`
}

type switchDoc struct {
	V     int                    `json:"v"`
	Rules map[string]switchEntry `json:"rules"`
}

// Key is the name under which a rule is switched: provider/id.
func (r *Rule) Key() string {
	if r.Provider == "" {
		return r.ID
	}
	return r.Provider + "/" + r.ID
}

// Hash identifies the content of a rule: any change to what it does gives another hash.
func (r *Rule) Hash() string {
	b, _ := json.Marshal(r) // map keys are sorted, so this is stable
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Switchable reports whether the rule lets something through that would otherwise be held.
// Deny, destructive and irreversible rules only restrict, so they cannot be switched off.
func (r *Rule) Switchable() bool {
	if r.Deny {
		return false
	}
	switch r.EffectClass {
	case "REVERSIBLE_WRITE":
		return true
	case "READ_ONLY": // a custom rule that calls a write a read lets it through
		return !r.Builtin && r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS"
	}
	return false
}

// CheckKeys refuses two switchable rules with the same name: they would share one switch.
func (rs *RuleSet) CheckKeys() error {
	seen := map[string]bool{}
	for _, r := range rs.Rules {
		if !r.Switchable() {
			continue
		}
		if seen[r.Key()] {
			return fmt.Errorf("two rules are named %q: give your rule another id", r.Key())
		}
		seen[r.Key()] = true
	}
	return nil
}

// Switches reads the state file. Built-in rules are on unless switched off; all others are off
// unless switched on with a signature of the approver key.
type Switches struct {
	path string
	pub  ed25519.PublicKey // nil: nothing can be switched on

	mu   sync.Mutex
	seen map[string]switchEntry // newest entry seen per rule, to refuse an older file
}

// NewSwitches uses the state file of dataDir.
func NewSwitches(dataDir string, pub ed25519.PublicKey) *Switches {
	s := &Switches{path: filepath.Join(dataDir, StateFile), pub: pub, seen: map[string]switchEntry{}}
	s.Poll()
	return s
}

func readDoc(path string) (switchDoc, error) {
	d := switchDoc{V: 1, Rules: map[string]switchEntry{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil || d.V != 1 {
		return d, fmt.Errorf("%s is damaged", path)
	}
	if d.Rules == nil {
		d.Rules = map[string]switchEntry{}
	}
	return d, nil
}

// load reads the file and remembers the newest entry of every rule. Callers hold s.mu.
func (s *Switches) load() (switchDoc, error) {
	d, err := readDoc(s.path)
	for k, e := range d.Rules {
		if e.Version > s.seen[k].Version {
			s.seen[k] = e
		}
	}
	return d, err
}

// Poll reads the file so that a change is remembered even when no call arrives.
func (s *Switches) Poll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.load()
}

func signedBytes(key string, e switchEntry) []byte {
	return []byte(strings.Join([]string{"epimetheus-rule-v1", key, e.Hash, strconv.FormatBool(e.Enabled),
		strconv.FormatBool(e.Verified), strconv.FormatInt(e.Version, 10)}, "\x00"))
}

func (s *Switches) signed(key string, e switchEntry) bool {
	raw, err := base64.StdEncoding.DecodeString(e.Sig)
	return s.pub != nil && err == nil && ed25519.Verify(s.pub, signedBytes(key, e), raw)
}

// Status says whether a rule is on. Every doubt means off.
func (s *Switches) Status(r *Rule) string {
	if !r.Switchable() {
		return StatusFixed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return StatusOff
	}
	key := r.Key()
	e, ok := d.Rules[key]
	last, known := s.seen[key]
	switch {
	case known && (!ok || e.Version < last.Version): // removed or older file
		return StatusOff
	case !ok && r.Builtin:
		return StatusOn
	case !ok || !e.Enabled || e.Hash != r.Hash() || !s.signed(key, e):
		return StatusOff
	case r.Builtin || e.Verified || r.EffectClass == "READ_ONLY":
		return StatusOn
	}
	return StatusUnverified
}

// Apply returns the rule as it must be enforced. nil means the rule is off.
// An unverified rule comes back requiring approval.
func (s *Switches) Apply(r *Rule) (*Rule, string) {
	switch s.Status(r) {
	case StatusOff:
		return nil, "rule:" + r.ID + " is off"
	case StatusUnverified:
		c := *r
		c.RequireApproval = true
		return &c, "rule:" + r.ID + " is not verified yet"
	}
	return r, ""
}

func (s *Switches) write(d switchDoc) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), StateFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(b)
	if err := errors.Join(werr, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	return nil
}

// Set switches a rule. signer is required to switch on; switching off needs none.
func (s *Switches) Set(r *Rule, enabled bool, signer ed25519.PrivateKey) error {
	if !r.Switchable() {
		return fmt.Errorf("%s only restricts: it cannot be switched", r.Key())
	}
	if enabled && len(signer) == 0 {
		return errors.New("switching a rule on needs the approver key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		if enabled {
			return err
		}
		d = switchDoc{V: 1, Rules: map[string]switchEntry{}} // damaged: everything is off anyway
	}
	key := r.Key()
	old := d.Rules[key]
	e := switchEntry{Hash: r.Hash(), Enabled: enabled, Proof: old.Proof, Version: max(time.Now().UnixMilli(), old.Version+1, s.seen[key].Version+1)}
	if enabled {
		e.Verified = verifyProof(signer.Public().(ed25519.PublicKey), key, e.Hash, e.Proof)
		e.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(signer, signedBytes(key, e)))
	}
	d.Rules[key] = e
	if err := s.write(d); err != nil {
		return err
	}
	s.seen[key] = e
	return nil
}

func proofBytes(key, hash string) []byte {
	return []byte("epimetheus-proof-v1\x00" + key + "\x00" + hash)
}

func verifyProof(pub ed25519.PublicKey, key, hash, proof string) bool {
	return pub != nil && ed25519.Verify(pub, proofBytes(key, hash), decode(proof))
}

// Proven reports whether this version of the rule passed a trial.
func (s *Switches) Proven(r *Rule) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	return err == nil && verifyProof(s.pub, r.Key(), r.Hash(), d.Rules[r.Key()].Proof)
}

// MarkProven records a successful trial. A rule that was off stays off.
func (s *Switches) MarkProven(r *Rule, signer ed25519.PrivateKey) error {
	on := s.Status(r) != StatusOff
	s.mu.Lock()
	d, err := s.load()
	if err == nil {
		e := d.Rules[r.Key()]
		e.Proof = base64.StdEncoding.EncodeToString(ed25519.Sign(signer, proofBytes(r.Key(), r.Hash())))
		d.Rules[r.Key()] = e
		err = s.write(d)
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if !on { // write a proper "off" entry
		return s.Set(r, false, nil)
	}
	return s.Set(r, true, signer)
}

func decode(s string) []byte { b, _ := base64.StdEncoding.DecodeString(s); return b }
