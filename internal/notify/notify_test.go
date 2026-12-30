package notify

import (
	"context"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// The watcher reads through its own store, like `epimetheus notify` beside a running proxy.
func TestWatchAnnouncesOnce(t *testing.T) {
	dir := t.TempDir()
	writer, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 10)
	go Watch(ctx, reader, 10*time.Millisecond, func(s string) error { got <- s; return nil }, func(string) error { return nil })
	writer.PutApproval(&ledger.Approval{ID: "a1", Status: "PENDING", CreatedAt: time.Now()})
	writer.Flush()
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("no notification")
	}
	time.Sleep(100 * time.Millisecond)
	if len(got) != 0 {
		t.Fatal("announced twice")
	}
}

func TestWatchAnnouncesRejectedKeyOnce(t *testing.T) {
	dir := t.TempDir()
	st, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 10)
	none := func(string) error { return nil }
	go Watch(ctx, st, 10*time.Millisecond, none, func(s string) error { got <- s; return nil })
	time.Sleep(100 * time.Millisecond)
	for range 2 {
		if _, _, err := ledger.KeyRejected(dir, "github", 0, 401); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("no notification")
	}
	time.Sleep(100 * time.Millisecond)
	if len(got) != 0 {
		t.Fatal("announced twice")
	}
}
