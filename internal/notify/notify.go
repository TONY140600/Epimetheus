// Package notify tells the operator that a call is waiting for a decision.
package notify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// message is fixed text plus a number: nothing written by the agent reaches the notification.
func message(n int) string {
	return fmt.Sprintf("Actions waiting for you: %d. Open the Terminal or the inspector to approve or reject.", n)
}

// Desktop shows a system notification where the system has a way to do it.
func Desktop(text string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("osascript", "-e", fmt.Sprintf("display notification %q with title \"Epimetheus\" sound name \"Glass\"", text)).Run()
	case "linux":
		return exec.Command("notify-send", "Epimetheus", text).Run()
	}
	return fmt.Errorf("no desktop notifications on %s", runtime.GOOS)
}

// fresh returns how many approvals are pending if at least one has not been announced yet.
func fresh(st *ledger.Store, seen map[string]bool) int {
	pending, isNew := 0, false
	for _, a := range st.Approvals() {
		if a.Status != "PENDING" {
			continue
		}
		pending++
		if !seen[a.ID] {
			seen[a.ID], isNew = true, true
		}
	}
	if !isNew {
		return 0
	}
	return pending
}

// freshKeys returns the advice for service keys refused since the last look.
func freshKeys(dir string, seen map[string]bool) (out []string) {
	for _, k := range ledger.RejectedKeys(dir) {
		id := k.Service + " " + k.Since.Format(time.RFC3339Nano)
		if !seen[id] {
			seen[id] = true
			out = append(out, ledger.RejectedMessage(dir, k.Service, k.Status))
		}
	}
	return out
}

// Watch announces new pending approvals with send, and newly refused service keys with tell,
// until the context ends.
func Watch(ctx context.Context, st *ledger.Store, every time.Duration, send, tell func(string) error) {
	if os.Getenv("EPIMETHEUS_NOTIFY") == "0" {
		return
	}
	seen, seenKeys := map[string]bool{}, map[string]bool{}
	freshKeys(st.Dir(), seenKeys) // refused before this watch started: already announced, and in the inspector
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := st.Refresh(); err == nil {
			if n := fresh(st, seen); n > 0 {
				fmt.Fprintln(os.Stderr, "epimetheus: "+message(n))
				_ = send(message(n)) // the line above remains if the system cannot notify
			}
		}
		for _, text := range freshKeys(st.Dir(), seenKeys) {
			if err := tell(text); err != nil { // no notifications here: the text must not be lost
				fmt.Fprintln(os.Stderr, "epimetheus: "+text)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
