package notify

import (
	"os/exec"
	"strings"
	"testing"
)

func TestButtons(t *testing.T) {
	s := script("/a b/epimetheus", "/it's/data")
	if out, err := exec.Command("sh", "-n", "-c", s).CombinedOutput(); err != nil {
		t.Errorf("%s", out)
	}
	if !strings.Contains(s, `it'\''s`) {
		t.Errorf("path not quoted: %s", s)
	}
	if got := strings.Join(inspectorArgs("/d", "/r"), " "); got != "ui --port 0 --open --data-dir /d --rules /r" {
		t.Error(got)
	}
}
