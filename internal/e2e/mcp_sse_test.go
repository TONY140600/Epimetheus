package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/saga"
)

func TestSSEStreamsIncrementallyAndRecordsUsage(t *testing.T) {
	sse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n")
		f.Flush()
		time.Sleep(500 * time.Millisecond)
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":15}}\n\n")
		f.Flush()
	}))
	defer sse.Close()
	eng, srv, st := mk(t, sse.URL, "guarded", "", "")
	req, _ := http.NewRequest("POST", srv.URL+"/anthropic/v1/messages", strings.NewReader(`{"model":"claude-x","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	if first := time.Since(start); first > 350*time.Millisecond || !strings.Contains(string(buf[:n]), "message_start") {
		t.Fatalf("first chunk must be streamed immediately (took %v): %q", first, buf[:n])
	}
	rest, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(rest), "message_delta") {
		t.Fatal("stream truncated")
	}
	st.Flush()
	evs := st.Events(eng.Branch().ID)
	if len(evs) != 1 || evs[0].Metadata.TokensIn != 25 || evs[0].Metadata.TokensOut != 15 || evs[0].Metadata.Model == nil || *evs[0].Metadata.Model != "claude-x" || !evs[0].Metadata.Streamed {
		t.Fatalf("usage not recorded: %+v", evs)
	}
	blob, _ := st.GetBlob(evs[0].ResponseBlob)
	if !strings.Contains(string(blob), "message_start") || !strings.Contains(string(blob), "message_delta") {
		t.Fatal("full stream must be stored for replay")
	}
}

func TestMCPWrapGateUndoAndRollback(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	logf := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("FAKE_LOG", logf)
	st, _ := ledger.Open(t.TempDir())
	defer st.Close()
	rs, _ := rules.Load("")
	extra, err := rules.Parse([]byte(`rules:
  - id: create_ticket
    match: { tool: create_ticket }
    effect_class: REVERSIBLE_WRITE
    compensate:
      strategy: mcp_inverse
      tool: delete_ticket
      args_template: '{"id":{{res.body.json.id}}}'
`), "x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	rs.Rules = append(extra, rs.Rules...)
	argv := []string{"python3", "testdata/fake_mcp.py"}
	mc, _ := json.Marshal(argv)
	eng, err := proxy.New(proxy.Config{Store: st, Rules: rs, Mode: "guarded", HoldTimeout: 10 * time.Second, RunName: "mcp", Meta: map[string]string{"mcp_cmd": string(mc)}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- eng.MCPWrap(ctx, argv, inR, outW); outW.Close() }()
	rd := bufio.NewReader(outR)
	call := func(id int, method string, params any) map[string]any {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		_, _ = inW.Write(append(b, '\n'))
		line, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(line, &m)
		return m
	}
	call(1, "initialize", map[string]any{})
	call(2, "tools/list", map[string]any{})
	if r := call(3, "tools/call", map[string]any{"name": "get_ticket", "arguments": map[string]any{"id": 1}}); r["error"] != nil {
		t.Fatalf("read call failed: %v", r)
	}
	call(4, "tools/call", map[string]any{"name": "create_ticket", "arguments": map[string]any{"title": "x"}})

	// destructive tool (no annotation, no rule) must be held and then rejected
	type res struct{ m map[string]any }
	held := make(chan map[string]any, 1)
	go func() {
		held <- call(5, "tools/call", map[string]any{"name": "drop_table", "arguments": map[string]any{"t": "users"}})
	}()
	a := waitPending(t, st)
	if b, _ := os.ReadFile(logf); strings.Contains(string(b), "drop_table") {
		t.Fatal("held MCP tool reached the server")
	}
	if err := proxy.Decide(st, a.ID, "REJECTED", "no way", "", 0); err != nil {
		t.Fatal(err)
	}
	m := <-held
	if !strings.Contains(fmt.Sprint(m["result"]), "isError:true") {
		t.Fatalf("rejected call must return isError: %v", m)
	}
	if b, _ := os.ReadFile(logf); strings.Contains(string(b), "drop_table") {
		t.Fatal("rejected tool executed")
	}

	evs := st.Events(eng.Branch().ID)
	if len(evs) != 3 || evs[0].EffectClass != "READ_ONLY" || evs[1].Compensation == nil || evs[1].Compensation.Status != "READY" || evs[2].Kind != ledger.KindToolCallRejected {
		t.Fatalf("unexpected MCP events: %+v", evs)
	}
	rep, err := saga.Rollback(ctx, st, eng.Run(), eng.Branch(), saga.Options{Apply: true})
	if err != nil || rep.Status != "ROLLED_BACK" {
		t.Fatalf("mcp rollback: %+v %v", rep, err)
	}
	if b, _ := os.ReadFile(logf); !strings.Contains(string(b), `delete_ticket {"id": 1}`) {
		t.Fatalf("inverse MCP call not executed:\n%s", b)
	}
	inW.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("wrapper did not exit on stdin close")
	}
}
