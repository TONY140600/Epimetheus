package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacMode(t *testing.T) {
	answers := func(a ...string) asker {
		return func(string, bool) (string, error) { v := a[0]; a = a[1:]; return v, nil }
	}
	if m, err := chooseMode(answers("")); m != "docker" || err != nil {
		t.Fatal(m, err)
	}
	if _, err := chooseMode(answers("2", "no")); err == nil {
		t.Fatal("the warning must be confirmed")
	}
	dir := t.TempDir()
	if _, err := writeMacSetup(dir, "/bin/it's", "PUB", answers("github,x=api.x.com")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "start.sh"))
	for _, want := range []string{`'/bin/it'\''s'`, "--only-listed", "'x=https://api.x.com'", "'PUB'"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
}
