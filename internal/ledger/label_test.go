package ledger

import "testing"

func TestRunLabel(t *testing.T) {
	for status, want := range map[string]string{"RUNNING": "RECORDED", "ROLLED_BACK": "ROLLED_BACK", "PARTIAL_ROLLBACK": "PARTIAL_ROLLBACK"} {
		if got := (Run{Status: status}).Label(); got != want {
			t.Errorf("%s: %s", status, got)
		}
	}
}
