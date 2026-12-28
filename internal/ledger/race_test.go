package ledger

import (
	"testing"
	"time"
)

// Updating an event must not touch the copy the writer is saving. Meaningful with -race:
// the fillers keep the writer busy while the target is updated.
func TestUpdateWhileWriting(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < 20; i++ {
		for n := 0; n < 300; n++ {
			st.PutEvent(&Event{EventID: NewID("evt"), RunID: "r", BranchID: "b", Seq: n})
		}
		e := Event{EventID: NewID("evt"), RunID: "r", BranchID: "t", Seq: i}
		st.PutEvent(&e)
		time.Sleep(8 * time.Millisecond)
		e.Kind = "UPDATED"
		st.PutEvent(&e)
		st.Flush()
	}
}
