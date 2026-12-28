package main

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// secretsIn refuses an agent folder that holds Epimetheus data or a .env with real keys.
func secretsIn(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git") {
			return filepath.SkipDir
		}
		bad := false
		switch d.Name() {
		case "vault.key", "vault.enc", "keys.enc", "ledger.jsonl", "approver.key":
			bad = true
		case ".env":
			for name, v := range readEnvFile(p) {
				if _, secret := secretVars[name]; secret && v != "" && !strings.HasPrefix(v, "epi_") {
					bad = true
				}
			}
		}
		if bad {
			return fmt.Errorf("the agent could read %s: choose a folder without keys or Epimetheus data", p)
		}
		return nil
	})
}
