package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/saga"
	"github.com/tony140600/epimetheus/internal/ui"
)

// fakeGitHub is an in-memory stand-in: the demo never leaves this machine.
type fakeGitHub struct {
	mu          sync.Mutex
	open        map[int]bool
	next        int
	mainDeleted bool
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	out := map[string]any{"ok": true}
	switch {
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
		g.next++
		g.open[g.next] = true
		out = map[string]any{"number": g.next}
	case r.Method == "PATCH" && strings.Contains(string(body), "closed"):
		var n int
		if _, err := fmt.Sscanf(r.URL.Path, "/repos/demo/app/issues/%d", &n); err == nil {
			delete(g.open, n)
		}
	case r.Method == "DELETE" && strings.HasSuffix(r.URL.Path, "/git/refs/heads/main"):
		g.mainDeleted = true
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (g *fakeGitHub) state() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	branch := "exists"
	if g.mainDeleted {
		branch = "DELETED"
	}
	return fmt.Sprintf("open issues: %d, main branch: %s", len(g.open), branch)
}

func serveLocal(h http.Handler) (url string, stop func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.Serve(ln) }()
	return "http://" + ln.Addr().String(), func() { _ = s.Close() }, nil
}

// cmdDemo shows hold, approval and rollback against a fake GitHub. It uses a temporary ledger
// and ignores every approval setting and key of the user: nothing real can be touched.
func cmdDemo(args []string) error {
	var c common
	fs := newFS("demo", &c)
	if _, _, err := parse(fs, args); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "epimetheus-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	proxy.SetApprovalKey("")
	if err := proxy.SetApproverPublicKey(""); err != nil {
		return err
	}
	st, err := ledger.Open(dir)
	if err != nil {
		return err
	}
	defer st.Close()
	rs, err := rules.Load("")
	if err != nil {
		return err
	}
	ctx, cancel := sigCtx()
	defer cancel()

	gh := &fakeGitHub{open: map[int]bool{}}
	ghURL, stopGH, err := serveLocal(gh)
	if err != nil {
		return err
	}
	defer stopGH()
	eng, err := proxy.New(proxy.Config{Store: st, Rules: rs, Mode: "guarded", RunName: "demo", ScrubPII: true,
		Upstreams: map[string]string{"github": ghURL}})
	if err != nil {
		return err
	}
	eng.Start(ctx)
	prox, stopProxy, err := serveLocal(eng)
	if err != nil {
		return err
	}
	defer stopProxy()
	tok := newToken()
	inspector, stopUI, err := serveLocal(ui.Handler(st, tok))
	if err != nil {
		return err
	}
	defer stopUI()

	lines := make(chan string)
	go func() {
		defer close(lines)
		for in := bufio.NewScanner(os.Stdin); in.Scan(); {
			lines <- strings.ToLower(strings.TrimSpace(in.Text()))
		}
	}()

	call := func(method, path, body string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, method, prox+"/github/repos/demo/app"+path, strings.NewReader(body))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, nil
	}

	fmt.Printf("Epimetheus demo: a scripted agent works on a FAKE GitHub. No account, no network.\nWeb inspector: %s/#token=%s\n\n", inspector, tok)
	fmt.Println("1. The agent does ordinary work")
	for i := 1; i <= 3; i++ {
		code, err := call("POST", "/issues", fmt.Sprintf(`{"title":"triage %d"}`, i))
		if err != nil {
			return err
		}
		fmt.Printf("   create issue #%d -> %d\n", i, code)
	}
	fmt.Printf("   fake GitHub now: %s\n\n2. The agent tries to delete the main branch\n", gh.state())

	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := call("DELETE", "/git/refs/heads/main", "")
		done <- result{code, err}
	}()
	var pending string
	for pending == "" {
		select {
		case r := <-done:
			return fmt.Errorf("demo: the delete was not held (status %d, %v)", r.code, r.err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		for _, a := range st.Approvals() {
			if a.Status == "PENDING" {
				pending = a.ID
			}
		}
	}
	fmt.Print("   HELD: nothing has been sent. Let it through? Type y to approve, Enter to reject\n   (or decide in the web inspector): ")
	var res result
	answer := lines
wait:
	for {
		select {
		case line, ok := <-answer:
			answer = nil
			status := "REJECTED"
			if ok && (line == "y" || line == "yes") {
				status = "APPROVED"
			}
			// An error means the browser decided first: its decision stands.
			_ = proxy.Decide(st, pending, status, "demo", "", 0)
		case res = <-done:
			break wait
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if res.err != nil {
		return res.err
	}
	verdict := "rejected: the agent got an error"
	if res.code < 300 {
		verdict = "approved: the call was sent"
	}
	fmt.Printf("\n   %s (%d)\n   fake GitHub now: %s\n\n3. Undo what the agent did\n", verdict, res.code, gh.state())

	rep, err := saga.Rollback(ctx, st, eng.Run(), eng.Branch(), saga.Options{Apply: true})
	if err != nil {
		return err
	}
	for _, it := range rep.Items {
		if it.Method == "" {
			fmt.Printf("   #%d the delete -> CANNOT BE UNDONE (that is why it was held)\n", it.Seq)
			continue
		}
		fmt.Printf("   #%d %s %s -> %s\n", it.Seq, it.Method, strings.TrimPrefix(it.Target, ghURL), it.Status)
	}
	fmt.Printf("   %s\n   fake GitHub now: %s\n\n", rep.Status, gh.state())
	st.Flush()
	n, err := st.Verify(eng.Run().ID)
	if err != nil {
		return err
	}
	fmt.Printf("4. Audit log: %d records, hash chain intact\n\nNext: epimetheus run --mode live -- <your agent command>\n", n)
	return nil
}
