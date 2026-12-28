package proxy

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"strconv"
	"strings"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// approvalKey, when set (EPIMETHEUS_APPROVAL_KEY), makes every APPROVED decision carry an HMAC.
// The proxy only honours signed approvals, so an agent that can write to the data directory
// (or reach the inspector port) but does not hold the key cannot approve its own calls.
var approvalKey []byte

// SetApprovalKey enables (non-empty) or disables (empty) signed approvals.
func SetApprovalKey(k string) {
	if k == "" {
		approvalKey = nil
		return
	}
	approvalKey = []byte(k)
}

// ApprovalKeySet reports whether signed approvals are enforced.
func ApprovalKeySet() bool { return len(approvalKey) > 0 || len(approverPub) > 0 }

func decisionBytes(a *ledger.Approval) []byte {
	return []byte(strings.Join([]string{a.ID, a.RunID, a.Method, a.Target, a.Status, a.DecisionMsg, a.ModifiedBody,
		strconv.FormatInt(a.GrantUntil.Unix(), 10), a.RequestHash, a.Preview, a.Reason}, "\x00"))
}

func signDecision(a *ledger.Approval) string {
	if len(approverSigner) > 0 {
		return sigPrefix + base64.StdEncoding.EncodeToString(ed25519.Sign(approverSigner, decisionBytes(a)))
	}
	m := hmac.New(sha256.New, approvalKey)
	m.Write(decisionBytes(a))
	return hex.EncodeToString(m.Sum(nil))
}

// sameCall reports whether the stored record still describes the call that is being held.
// The record lives on disk: without this, another writer could show the operator a harmless
// call under the ID of a dangerous one and have it signed.
func sameCall(held, stored *ledger.Approval) bool {
	return held.ID == stored.ID && held.RunID == stored.RunID && held.Method == stored.Method && held.Target == stored.Target &&
		held.RequestHash == stored.RequestHash && held.Preview == stored.Preview && held.Reason == stored.Reason
}

// DecisionTrusted reports whether an approval may be acted on. Without a key every decision is
// trusted. With a key an APPROVED decision must carry a valid signature; rejections and
// timeouts can only make the proxy more restrictive, so they need none.
func DecisionTrusted(a *ledger.Approval) bool {
	if a.Status != "APPROVED" {
		return true
	}
	if len(approverPub) > 0 {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(a.Sig, sigPrefix))
		return strings.HasPrefix(a.Sig, sigPrefix) && err == nil && ed25519.Verify(approverPub, decisionBytes(a), raw)
	}
	if len(approvalKey) == 0 {
		return true
	}
	return hmac.Equal([]byte(a.Sig), []byte(signDecision(a)))
}

// ChildEnv is the environment handed to the agent or MCP server: the parent's environment minus
// the secrets that protect Epimetheus itself, plus any extra NAME=VALUE entries.
func ChildEnv(extra ...string) []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "EPIMETHEUS_VAULT_KEY=") || strings.HasPrefix(kv, "EPIMETHEUS_APPROVAL_KEY=") || strings.HasPrefix(kv, "EPIMETHEUS_APPROVER_PASSPHRASE=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, extra...)
}
