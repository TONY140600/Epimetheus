package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScrubber(t *testing.T) {
	sc := Scrubber{PII: true}
	in := `{"token":"abc","note":"key sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAA and ghp_` + strings.Repeat("a", 36) + ` mail bob@example.com card 4242 4242 4242 4242","n":1}`
	out := string(sc.Bytes([]byte(in)))
	for _, bad := range []string{"sk-ant-api03", "ghp_", "bob@example.com", "4242 4242", `"abc"`} {
		if strings.Contains(out, bad) {
			t.Errorf("leaked %q in %s", bad, out)
		}
	}
	if !strings.Contains(out, `"n":1`) {
		t.Errorf("non-sensitive data damaged: %s", out)
	}
}

func TestStoreForkHistoryAndChain(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	run, main := st.CreateRun("r", "guarded", nil)
	for i := 1; i <= 5; i++ {
		seq := st.ReserveSeq(main.ID)
		st.PutEvent(&Event{EventID: NewID("evt"), RunID: run.ID, BranchID: main.ID, Seq: seq, Kind: KindToolCallCommitted})
	}
	fk, err := st.Fork(run.ID, main.ID, 3, "alt")
	if err != nil {
		t.Fatal(err)
	}
	if s := st.ReserveSeq(fk.ID); s != 4 {
		t.Fatalf("fork seq should continue at 4, got %d", s)
	}
	st.PutEvent(&Event{EventID: NewID("evt"), RunID: run.ID, BranchID: fk.ID, Seq: 4, Kind: KindToolCallCommitted})
	h := st.History(fk.ID)
	if len(h) != 4 || h[2].Seq != 3 || h[3].Seq != 4 {
		t.Fatalf("effective history wrong: %d events", len(h))
	}
	if n, err := st.Verify(run.ID); err != nil || n < 8 {
		t.Fatalf("verify: n=%d err=%v", n, err)
	}
	st.Close()

	// reopen: state reconstructed, tamper detected
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(st2.Events(main.ID)) != 5 || len(st2.Branches(run.ID)) != 2 {
		t.Fatal("reload mismatch")
	}
	st2.Close()
	p := filepath.Join(dir, "ledger.jsonl")
	b, _ := os.ReadFile(p)
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), `"seq":2`, `"seq":9`, 1)), 0o600)
	st3, _ := Open(dir)
	defer st3.Close()
	if _, err := st3.Verify(run.ID); err == nil {
		t.Fatal("tampering not detected")
	}
}

func TestVaultRoundTrip(t *testing.T) {
	dir := t.TempDir()
	v, _ := OpenVault(dir)
	ref, err := v.Put("github", map[string]string{"Authorization": "Bearer secret-value"})
	if err != nil {
		t.Fatal(err)
	}
	v2, _ := OpenVault(dir)
	got, err := v2.Get(ref)
	if err != nil || got["Authorization"] != "Bearer secret-value" {
		t.Fatalf("%v %v", got, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "vault.enc"))
	if strings.Contains(string(raw), "secret-value") {
		t.Fatal("vault is not encrypted")
	}
}

// Each known secret format must be redacted. The samples are assembled at runtime so that
// secret scanners do not flag this file.
func TestScrubberKnownSecretFormats(t *testing.T) {
	sc := Scrubber{}
	rep := func(c string, n int) string { return strings.Repeat(c, n) }
	cases := map[string]string{
		"anthropic":  "sk" + "-ant-" + rep("A", 24),
		"openai":     "sk" + "-" + rep("B", 24),
		"stripe":     "sk" + "_live_" + rep("c", 24),
		"github":     "gh" + "p_" + rep("d", 36),
		"github_pat": "github" + "_pat_" + rep("e", 44),
		"aws":        "AK" + "IA" + rep("F", 16),
		"slack":      "xo" + "xb-" + rep("1", 12),
		"jwt":        "eyJ" + rep("a", 10) + ".eyJ" + rep("b", 10) + "." + rep("c", 10),
		"bearer":     "Bearer " + rep("z", 24),
	}
	for name, secret := range cases {
		out := string(sc.Bytes([]byte(`{"note":"value ` + secret + ` end"}`)))
		if strings.Contains(out, secret) || strings.Contains(out, rep("z", 24)) && name == "bearer" {
			t.Errorf("%s: secret not redacted: %s", name, out)
		}
	}
}

func TestScrubberFormEncoded(t *testing.T) {
	sc := Scrubber{PII: true}
	in := "email=form.user%40example.com&email2=a.b@example.com&card=4242424242424242&token=abc123&password=hunter2&page=2"
	out := string(sc.Bytes([]byte(in)))
	for _, bad := range []string{"form.user", "a.b@example.com", "4242424242424242", "abc123", "hunter2"} {
		if strings.Contains(out, bad) {
			t.Errorf("leaked %q in %s", bad, out)
		}
	}
	if !strings.Contains(out, "page=2") {
		t.Errorf("non-sensitive data damaged: %s", out)
	}
	got := (Scrubber{}).String("q=x&token=abc123")
	if strings.Contains(got, "abc123") {
		t.Errorf("credential kv must be redacted even without PII scrubbing: %s", got)
	}
}
