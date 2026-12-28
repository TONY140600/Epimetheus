package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

func TestImportMovesKeysAndVault(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "epimetheus-data")
	st, err := ledger.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := st.Vault.Put("github", map[string]string{"Authorization": "old"})
	st.Close()
	_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("GITHUB_TOKEN='real-token-123'\nREPO='a/b'\n"), 0o600)
	if done, err := importEnv(dir, "a long passphrase"); err != nil || len(done) != 1 {
		t.Fatal(done, err)
	}
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	if strings.Contains(string(env), "real-token") || !strings.Contains(string(env), "REPO='a/b'") {
		t.Fatalf("%s", env)
	}
	if _, err := os.Stat(filepath.Join(data, "vault.key")); err == nil {
		t.Fatal("vault.key is still there")
	}
	st, err = ledger.Open(data)
	if err != nil || !st.Vault.Locked() {
		t.Fatal("must open locked", err)
	}
	defer st.Close()
	sock := filepath.Join(t.TempDir(), "s")
	if err := proxy.WaitUnlock(st, sock); err != nil {
		t.Fatal(err)
	}
	defer proxy.UseKeys(nil)
	if proxy.SendUnlock(sock, "wrong") == nil {
		t.Fatal("wrong passphrase accepted")
	}
	if err := proxy.SendUnlock(sock, "a long passphrase"); err != nil {
		t.Fatal(err)
	}
	if h, err := st.Vault.Get(ref); err != nil || h["Authorization"] != "old" {
		t.Fatal("old data lost", err)
	}
}
