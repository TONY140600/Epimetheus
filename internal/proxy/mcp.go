package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type toolAnno struct{ ReadOnly, Destructive *bool }

// MCPWrap runs an MCP server (stdio transport) behind Epimetheus: every tools/call
// is classified, recorded, optionally held for approval, and replayable.
func (e *Engine) MCPWrap(ctx context.Context, argv []string, in io.Reader, out io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = ChildEnv()
	cmd.Stderr = os.Stderr
	sin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	sout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	var outMu, inMu sync.Mutex
	toClient := func(b []byte) {
		outMu.Lock()
		_, _ = out.Write(append(bytes.TrimRight(b, "\n"), '\n'))
		outMu.Unlock()
	}
	toServer := func(b []byte) {
		inMu.Lock()
		_, _ = sin.Write(append(bytes.TrimRight(b, "\n"), '\n'))
		inMu.Unlock()
	}
	var mu sync.Mutex
	annos := map[string]toolAnno{}
	listIDs := map[string]bool{}
	waiters := map[string]chan rpcMsg{}

	// server -> client
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		rd := bufio.NewReaderSize(sout, 1<<20)
		for {
			line, err := rd.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				var m rpcMsg
				if json.Unmarshal(line, &m) == nil && len(m.ID) > 0 && m.Method == "" {
					id := string(m.ID)
					mu.Lock()
					ch, isCall := waiters[id]
					if isCall {
						delete(waiters, id)
					}
					isList := listIDs[id]
					delete(listIDs, id)
					mu.Unlock()
					if isList {
						var res struct {
							Tools []struct {
								Name string `json:"name"`
								Anno *struct {
									RO *bool `json:"readOnlyHint"`
									D  *bool `json:"destructiveHint"`
								} `json:"annotations"`
							} `json:"tools"`
						}
						if json.Unmarshal(m.Result, &res) == nil {
							mu.Lock()
							for _, t := range res.Tools {
								if t.Anno != nil {
									annos[t.Name] = toolAnno{t.Anno.RO, t.Anno.D}
								}
							}
							mu.Unlock()
						}
					}
					if isCall {
						ch <- m
						continue
					}
				}
				toClient(line)
			}
			if err != nil {
				return
			}
		}
	}()

	// client -> server
	var wg sync.WaitGroup
	rd := bufio.NewReaderSize(in, 1<<20)
	for {
		line, err := rd.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var m rpcMsg
			clean, ok := normalizeRPC(line)
			if !ok {
				e.cfg.Logf("BLOCK mcp message: batch or ambiguous JSON-RPC, nothing was sent")
				toClient([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"Epimetheus: batch or ambiguous messages are not allowed"}}`))
			} else if line = clean; json.Unmarshal(line, &m) == nil && m.Method == "tools/call" && len(m.ID) == 0 {
				e.cfg.Logf("BLOCK mcp tools/call without id, nothing was sent")
			} else if json.Unmarshal(line, &m) == nil && m.Method == "tools/list" && len(m.ID) > 0 {
				mu.Lock()
				listIDs[string(m.ID)] = true
				mu.Unlock()
				toServer(line)
			} else if json.Unmarshal(line, &m) == nil && m.Method == "tools/call" && len(m.ID) > 0 {
				wg.Add(1)
				go func(m rpcMsg) {
					defer wg.Done()
					e.mcpCall(ctx, m, &mu, annos, waiters, toClient, toServer)
				}(m)
			} else {
				toServer(line)
			}
		}
		if err != nil {
			break
		}
	}
	wg.Wait()
	_ = sin.Close()
	<-srvDone
	return cmd.Wait()
}

// normalizeRPC accepts one JSON object and re-encodes it, so that the server reads
// exactly what was classified: repeated keys collapse, and batches and keys that
// differ only in case from a JSON-RPC member are refused.
func normalizeRPC(line []byte) ([]byte, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(line, &obj) != nil || obj == nil {
		return nil, false
	}
	for k := range obj {
		for _, want := range []string{"jsonrpc", "id", "method", "params", "result", "error"} {
			if k != want && strings.EqualFold(k, want) {
				return nil, false
			}
		}
	}
	b, err := json.Marshal(obj)
	return b, err == nil
}

func rpcError(id json.RawMessage, text string) []byte {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id),
		"result": map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": text}}}})
	return b
}

func (e *Engine) mcpCall(ctx context.Context, m rpcMsg, mu *sync.Mutex, annos map[string]toolAnno, waiters map[string]chan rpcMsg, toClient, toServer func([]byte)) {
	var p struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"arguments"`
	}
	_ = json.Unmarshal(m.Params, &p)
	run, br := e.run, e.branch
	var args any
	if len(p.Args) > 0 {
		dec := json.NewDecoder(bytes.NewReader(p.Args))
		dec.UseNumber()
		_ = dec.Decode(&args)
	}
	canon, _ := json.Marshal(args)
	hash := "sha256:" + ledger.SHA256Hex([]byte("MCP\n"+p.Name+"\n"+string(canon)))

	if e.cfg.Replay != nil {
		if cached, div := e.lookupReplay(hash); cached != nil {
			body, _ := e.st.GetBlob(cached.ResponseBlob)
			out := []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, body))
			toClient(out)
			return
		} else if div != "" && e.cfg.Replay.Strict {
			toClient(rpcError(m.ID, "epimetheus_replay_divergence: "+div))
			return
		}
	}

	rule := e.cfg.Rules.FindTool(p.Name)
	class, reason := "", ""
	switch {
	case rule != nil:
		class, reason = rule.EffectClass, "rule:"+rule.ID
	default:
		mu.Lock()
		an, ok := annos[p.Name]
		mu.Unlock()
		switch {
		case ok && an.ReadOnly != nil && *an.ReadOnly:
			class, reason = ledger.ReadOnly, "mcp:readOnlyHint"
		case e.cfg.Rules.UnknownWrite == "allow":
			class, reason = ledger.ReversibleWrite, "default:unknown-write-allowed"
		default:
			class, reason = ledger.DestructiveWrite, "default:no-compensation-rule"
		}
	}
	rule, ruleNote, off := e.switched(rule)
	if off {
		class, reason = ledger.DestructiveWrite, ruleNote
	} else if ruleNote != "" {
		reason = ruleNote
	}
	seq := e.st.ReserveSeq(br.ID)
	ev := &ledger.Event{EventID: ledger.NewID("evt"), RunID: run.ID, BranchID: br.ID, ParentEventID: e.parentEvent(br), Seq: seq,
		TimestampVirtual: time.Now().UTC(), Kind: ledger.KindToolCallCommitted, EffectClass: class, RequestHash: hash}
	ev.Metadata = ledger.Metadata{Provider: "mcp", Method: "tools/call", Tool: p.Name, Path: p.Name, Reason: reason}
	reqBlob := func() { ev.RequestBlob = e.st.PutBlob(e.sc.Bytes(canon)) }

	if e.cfg.Mode == "guarded" && rule != nil && rule.Deny {
		b, _ := json.Marshal(map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "Epimetheus: tool blocked by policy rule " + rule.ID}}})
		ev.Kind = ledger.KindToolCallRejected
		reqBlob()
		ev.ResponseHash = "sha256:" + ledger.SHA256Hex(b)
		ev.ResponseBlob = e.st.PutBlob(b)
		e.st.PutEvent(ev)
		toClient([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, b)))
		return
	}
	if e.cfg.Mode == "guarded" && class == ledger.ReversibleWrite && rule != nil && (rule.Compensate == nil || rule.Compensate.Strategy == "none") {
		class, reason = ledger.DestructiveWrite, reason+": the rule stores no inverse"
		ev.EffectClass, ev.Metadata.Reason = class, reason
	}
	if e.cfg.Mode == "guarded" && class != ledger.ReadOnly && (class != ledger.ReversibleWrite || rule != nil && rule.RequireApproval) {
		appr := e.hold(ctx, ev, "MCP", p.Name, canon, reason)
		switch appr.Status {
		case "APPROVED":
			if appr.ModifiedBody != "" {
				p.Args = json.RawMessage(appr.ModifiedBody)
				_ = json.Unmarshal(p.Args, &args)
			}
			ev.Kind = ledger.KindToolCallCommitted
		default:
			msg := "Epimetheus: tool call " + strings.ToLower(appr.Status) + " by approval gate"
			if appr.DecisionMsg != "" {
				msg += ": " + appr.DecisionMsg
			}
			resp := map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": msg}}}
			b, _ := json.Marshal(resp)
			ev.Kind = ledger.KindToolCallRejected
			if appr.Status == "TIMEOUT" {
				ev.Kind = ledger.KindToolCallTimeout
			}
			reqBlob()
			ev.ResponseHash = "sha256:" + ledger.SHA256Hex(b)
			ev.ResponseBlob = e.st.PutBlob(b)
			e.st.PutEvent(ev)
			toClient([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, b)))
			return
		}
	}

	// forward with a private id so the response can be captured
	ch := make(chan rpcMsg, 1)
	mu.Lock()
	waiters[string(m.ID)] = ch
	mu.Unlock()
	fwd, _ := json.Marshal(rpcMsg{JSONRPC: "2.0", ID: m.ID, Method: "tools/call", Params: mustJSON(map[string]any{"name": p.Name, "arguments": json.RawMessage(orNull(p.Args))})})
	start := time.Now()
	toServer(fwd)
	var resp rpcMsg
	select {
	case resp = <-ch:
	case <-ctx.Done():
		return
	}
	ev.Metadata.LatencyMS = time.Since(start).Milliseconds()
	result := []byte(resp.Result)
	if len(resp.Error) > 0 {
		result = resp.Error
		ev.Metadata.StatusCode = 500
	} else {
		ev.Metadata.StatusCode = 200
		var r struct {
			IsError bool `json:"isError"`
		}
		if json.Unmarshal(result, &r) == nil && r.IsError {
			ev.Metadata.StatusCode = 500
		}
	}
	if class == ledger.ReversibleWrite && rule != nil && rule.Compensate != nil && ev.Metadata.StatusCode == 200 {
		ev.Compensation = e.mcpCompensation(rule, args, result)
		e.seal(ev)
	}
	reqBlob()
	ev.ResponseHash = "sha256:" + ledger.SHA256Hex(result)
	ev.ResponseBlob = e.st.PutBlob(e.sc.Bytes(result))
	e.st.PutEvent(ev)
	e.setLast(br, ev.EventID)
	out, _ := json.Marshal(resp)
	toClient(out)
}

func orNull(b json.RawMessage) []byte {
	if len(b) == 0 {
		return []byte("null")
	}
	return b
}
func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func (e *Engine) mcpCompensation(rule *rules.Rule, args any, result []byte) *ledger.Compensation {
	c := &ledger.Compensation{CompID: ledger.NewID("comp"), RuleID: rule.ID, Strategy: rule.Compensate.Strategy, Tool: rule.Compensate.Tool,
		Status: "READY", MaxAgeSec: rule.MaxAgeSec}
	var res any
	_ = json.Unmarshal(result, &res)
	// convenience: parse JSON carried inside result.content[0].text
	if m, ok := res.(map[string]any); ok {
		if cs, ok := m["content"].([]any); ok && len(cs) > 0 {
			if c0, ok := cs[0].(map[string]any); ok {
				if t, ok := c0["text"].(string); ok {
					var inner any
					if json.Unmarshal([]byte(t), &inner) == nil {
						m["json"] = inner
					}
				}
			}
		}
	}
	ctx := map[string]any{"req": map[string]any{"body": args}, "res": map[string]any{"body": res}}
	if c.Strategy != "mcp_inverse" {
		c.Status, c.Note = "UNRESOLVED", "MCP tools require strategy mcp_inverse"
		return c
	}
	a, err := rules.RenderBody(rule.Compensate.ArgsTemplate, nil, ctx)
	if err != nil {
		c.Status, c.Note = "UNRESOLVED", err.Error()
		return c
	}
	c.Args = a
	return c
}

// MCPOneShot starts an MCP server, calls one tool and returns the raw result (used by rollback).
func MCPOneShot(ctx context.Context, argv []string, tool string, args any, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = ChildEnv()
	cmd.Stderr = os.Stderr
	sin, _ := cmd.StdinPipe()
	sout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		return "", err
	}
	defer func() { _ = sin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	send := func(v any) { b, _ := json.Marshal(v); _, _ = sin.Write(append(b, '\n')) }
	rd := bufio.NewReaderSize(sout, 1<<20)
	await := func(id int) (rpcMsg, error) {
		for {
			line, err := rd.ReadBytes('\n')
			var m rpcMsg
			if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &m) == nil && string(m.ID) == fmt.Sprint(id) && m.Method == "" {
				return m, nil
			}
			if err != nil {
				return m, fmt.Errorf("mcp server closed: %v", err)
			}
		}
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "epimetheus-rollback", "version": "0.1.0"}}})
	if _, err := await(1); err != nil {
		return "", err
	}
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	m, err := await(2)
	if err != nil {
		return "", err
	}
	if len(m.Error) > 0 {
		return "", fmt.Errorf("mcp error: %s", m.Error)
	}
	var r struct {
		IsError bool `json:"isError"`
	}
	if json.Unmarshal(m.Result, &r) == nil && r.IsError {
		return "", fmt.Errorf("tool returned isError: %s", m.Result)
	}
	return string(m.Result), nil
}
