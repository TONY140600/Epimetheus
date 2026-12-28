package proxy

import (
	"strings"
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
)

func TestChildEnvDropsEpimetheusSecrets(t *testing.T) {
	t.Setenv("EPIMETHEUS_VAULT_KEY", "v")
	t.Setenv("EPIMETHEUS_APPROVAL_KEY", "a")
	t.Setenv("KEEP_ME", "1")
	env := strings.Join(ChildEnv("X=1"), "\n")
	if strings.Contains(env, "EPIMETHEUS_VAULT_KEY") || strings.Contains(env, "EPIMETHEUS_APPROVAL_KEY") {
		t.Fatal("secrets leaked to the child environment")
	}
	if !strings.Contains(env, "KEEP_ME=1") || !strings.Contains(env, "X=1") {
		t.Fatal("ordinary variables must be kept")
	}
}

func TestApproverKeyRoundTrip(t *testing.T) {
	old := kdfIterations
	kdfIterations = 100000
	defer func() { kdfIterations = old }()
	path := t.TempDir() + "/sub/approver.key"
	pub, err := GenerateApproverKey(path, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateApproverKey(path, "x"); err == nil {
		t.Fatal("must not overwrite an existing key")
	}
	if _, err := LoadApproverKey(path, "wrong passphrase!!"); err == nil {
		t.Fatal("wrong passphrase accepted")
	}
	priv, err := LoadApproverKey(path, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if err := SetApproverPublicKey(pub); err != nil {
		t.Fatal(err)
	}
	defer SetApproverPublicKey("")
	SetApproverSigner(priv)
	defer SetApproverSigner(nil)
	a := &ledger.Approval{ID: "appr_1", Method: "DELETE", Target: "/x", Status: "APPROVED"}
	if DecisionTrusted(a) {
		t.Fatal("unsigned approval trusted")
	}
	a.Sig = signDecision(a)
	if !DecisionTrusted(a) {
		t.Fatal("signed approval rejected")
	}
	a.Target = "/other"
	if DecisionTrusted(a) {
		t.Fatal("signature must bind the call it approves")
	}
}
