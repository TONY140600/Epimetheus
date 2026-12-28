package rules

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestSwitches(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	dir := t.TempDir()
	file := filepath.Join(dir, StateFile)
	mine := &Rule{ID: "r", Provider: "p", Method: "POST", PathPattern: "/x", EffectClass: "REVERSIBLE_WRITE"}
	bi := &Rule{ID: "b", Provider: "p", Method: "POST", PathPattern: "/y", EffectClass: "REVERSIBLE_WRITE", Builtin: true}
	s := NewSwitches(dir, pub)
	want := func(r *Rule, st string) {
		t.Helper()
		if got := s.Status(r); got != st {
			t.Fatalf("%s: got %q, want %q", r.ID, got, st)
		}
	}
	want(mine, StatusOff)
	want(bi, StatusOn)
	if s.Set(mine, true, nil) == nil {
		t.Fatal("switched on without a key")
	}
	if err := s.Set(mine, true, other); err != nil {
		t.Fatal(err)
	}
	want(mine, StatusOff) // signed with another key
	if err := s.Set(mine, true, priv); err != nil {
		t.Fatal(err)
	}
	want(mine, StatusUnverified)

	changed := *mine
	changed.PathPattern = "/**"
	want(&changed, StatusOff)

	on, _ := os.ReadFile(file)
	if err := s.Set(mine, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(bi, false, nil); err != nil {
		t.Fatal(err)
	}
	want(mine, StatusOff)
	want(bi, StatusOff)
	if err := os.WriteFile(file, on, 0o600); err != nil { // the old signed file is put back
		t.Fatal(err)
	}
	want(mine, StatusOff)
	want(bi, StatusOff)
	os.Remove(file)
	want(bi, StatusOff)
	os.WriteFile(file, []byte("{"), 0o600)
	want(bi, StatusOff)
}

func TestRestrictingRulesHaveNoSwitch(t *testing.T) {
	for _, r := range []*Rule{
		{ID: "d", Deny: true, EffectClass: "DESTRUCTIVE_WRITE"},
		{ID: "i", EffectClass: "IRREVERSIBLE"},
		{ID: "l", Method: "POST", EffectClass: "READ_ONLY", Builtin: true},
	} {
		if r.Switchable() {
			t.Fatalf("%s must not be switchable", r.ID)
		}
	}
	rs, err := LoadBuiltin()
	if err != nil || rs.CheckKeys() != nil {
		t.Fatal(err, rs.CheckKeys())
	}
}

func TestProofSurvivesSwitchingOff(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	s := NewSwitches(t.TempDir(), pub)
	r := &Rule{ID: "x", EffectClass: "REVERSIBLE_WRITE"}
	if err := s.MarkProven(r, key); err != nil || s.Status(r) != StatusOff {
		t.Fatalf("proof alone must not switch on: %v %s", err, s.Status(r))
	}
	for _, on := range []bool{true, false, true} {
		if err := s.Set(r, on, key); err != nil {
			t.Fatal(err)
		}
	}
	if s.Status(r) != StatusOn {
		t.Fatal(s.Status(r))
	}
	r.Note = "changed"
	if s.Proven(r) || s.Status(r) != StatusOff {
		t.Fatal("a changed rule must lose the proof")
	}
}
