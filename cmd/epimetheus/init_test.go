package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteSetup(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "Dockerfile"), nil, 0o644)
	agent := t.TempDir()
	dir := filepath.Join(src, "setup")
	run := func(answers ...string) error {
		_, err := writeSetup(dir, src, "PUBKEY", func(p string, secret bool) (string, error) {
			if len(answers) == 0 {
				t.Fatalf("unexpected question %q", p)
			}
			if (strings.HasPrefix(p, "GITHUB_TOKEN") || strings.HasPrefix(p, "SUPABASE_KEY")) && !secret {
				t.Errorf("%q would be echoed", p)
			}
			a := answers[0]
			answers = answers[1:]
			return a, nil
		})
		return err
	}
	// The source folder contains the setup: it must not be mounted into the agent.
	if err := run("github,supabase", "x=api.example.com", "tok$1", "o/r", "https://p.supabase.co/", "key", "node", src, agent); err != nil {
		t.Fatal(err)
	}
	compose, _ := os.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	for _, want := range []string{`"supabase=https://p.supabase.co"`, `"x=https://api.example.com"`, "--only-listed", "node:24-alpine", agent + ":/app:ro"} {
		if !strings.Contains(string(compose), want) {
			t.Errorf("compose lacks %s", want)
		}
	}
	if strings.Contains(string(compose), "tok$1") {
		t.Error("secret written into the compose file")
	}
	st, _ := os.Stat(filepath.Join(dir, ".env"))
	if st.Mode().Perm() != 0o600 {
		t.Errorf(".env mode %v", st.Mode())
	}
	// Second run: Enter keeps the saved values.
	if err := run("github", "", "", "", "", agent); err != nil {
		t.Fatal(err)
	}
	if env := readEnvFile(filepath.Join(dir, ".env")); env["GITHUB_TOKEN"] != "tok$1" || env["SUPABASE_KEY"] != "key" {
		t.Errorf("saved values lost: %v", env)
	}
}
