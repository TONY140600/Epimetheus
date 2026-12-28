package proxy

import (
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
)

func TestSealedUndo(t *testing.T) {
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &ledger.Compensation{Strategy: "http_inverse", Method: "PATCH", URL: "https://a/b", Body: "{}"}
	if err := st.Vault.Seal("evt", "", c); err != nil || !st.Vault.Sealed("evt", "", c) {
		t.Fatal("seal", err)
	}
	for name, ok := range map[string]bool{
		"other event":   st.Vault.Sealed("evt2", "", c),
		"other command": st.Vault.Sealed("evt", "rm", c),
	} {
		if ok {
			t.Error(name)
		}
	}
	c.Method = "DELETE"
	if st.Vault.Sealed("evt", "", c) {
		t.Error("altered undo accepted")
	}
}
