package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tony140600/epimetheus/internal/draft"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
)

const maxSpec, maxDraft = 50 << 20, 30

func cmdDraft(args []string) error {
	return draftRules(args, os.Getenv("GEMINI_API_KEY"), os.Stdout)
}

// draftRules is shared by the command and by the inspector button.
func draftRules(args []string, key string, w io.Writer) error {
	var c common
	f := newFS("rules draft", &c)
	name := f.String("name", "", "service name: the one of --upstream on the proxy (e.g. github)")
	spec := f.String("openapi", "", "OpenAPI 3 specification in JSON: file or https URL")
	mcp := f.Bool("mcp", false, "draft for an MCP server: give its command after --")
	var prefixes multi
	f.Var(&prefixes, "path", "only draft for calls under this path of the specification (repeatable)")
	existing := f.String("rules", "", "your current rules: calls they cover are skipped")
	out := f.String("out", "rules-drafts", "directory the draft file is written to")
	model := f.String("model", envOr("GEMINI_MODEL", "gemini-3.8-flash"), "Gemini model")
	api := f.String("gemini-url", "https://generativelanguage.googleapis.com", "Gemini API address")
	dry := f.Bool("dry-run", false, "only list what would be drafted: nothing is sent")
	_, cmdline, err := parse(f, args)
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`^[a-z0-9_-]+$`).MatchString(*name) || (*spec == "") == !*mcp || *mcp && len(cmdline) == 0 {
		return errors.New("usage: epimetheus rules draft --name github --openapi FILE|URL --path /repos/{owner}/{repo}/labels\n   or: epimetheus rules draft --name files --mcp -- <mcp server command...>")
	}
	var paths []string
	if *existing != "" {
		paths = append(paths, *existing)
	}
	file := filepath.Join(*out, *name+".json")
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	rs, err := rules.Load(*existing)
	if err != nil {
		return err
	}
	if old != nil {
		r, err := rules.Parse(old, file)
		if err != nil {
			return err
		}
		rs.Rules = append(rs.Rules, r...)
	}
	var ask draft.Ask
	if !*dry {
		if key == "" {
			return errors.New("set GEMINI_API_KEY (it is only sent to Gemini, never stored), or use --dry-run")
		}
		ask = gemini(*api, *model, key)
	}
	var res *draft.Result
	var todo []string
	if *mcp {
		tools, err := listTools(cmdline)
		if err != nil {
			return err
		}
		r, t, err := draft.MCP(*name, tools, rs, nil)
		if err != nil {
			return err
		}
		for _, x := range t {
			todo = append(todo, x.Name)
		}
		if res = r; len(todo) <= maxDraft && ask != nil {
			if res, _, err = draft.MCP(*name, tools, rs, ask); err != nil {
				return err
			}
		}
	} else {
		b, err := readSpec(*spec)
		if err != nil {
			return err
		}
		ops, err := draft.Operations(b, prefixes)
		if err != nil {
			return err
		}
		r, t, err := draft.HTTP(*name, ops, rs, nil)
		if err != nil {
			return err
		}
		for _, x := range t {
			todo = append(todo, x.Key())
		}
		if res = r; len(todo) <= maxDraft && ask != nil {
			if res, _, err = draft.HTTP(*name, ops, rs, ask); err != nil {
				return err
			}
		}
	}
	switch {
	case len(todo) == 0:
		fmt.Fprintln(w, "nothing to draft: no write calls here without a rule")
		return nil
	case len(todo) > maxDraft:
		return fmt.Errorf("%d calls to draft, at most %d at a time: narrow them down with --path", len(todo), maxDraft)
	case *dry:
		fmt.Fprintf(w, "%d calls would be drafted:\n  %s\n", len(todo), strings.Join(todo, "\n  "))
		return nil
	}
	list := func(title string, items []string) {
		if len(items) > 0 {
			fmt.Fprintf(w, "\n%s:\n  %s\n", title, strings.Join(items, "\n  "))
		}
	}
	list("Cannot be undone, according to the model (they keep asking for approval)", res.NotUndoable)
	list("Refused by the safety checks (they keep asking for approval)", res.Rejected)
	list("No answer from the model", res.Missing)
	if len(res.Rules) == 0 {
		fmt.Fprintln(w, "\nno rule written")
		return nil
	}
	b, err := draft.File(*name, old, res.Rules)
	if err != nil {
		return err
	}
	all, err := rules.Parse(b, file)
	if err != nil {
		return err
	}
	bi, err := rules.Load(*existing)
	if err != nil {
		return err
	}
	bi.Rules = append(bi.Rules, all...)
	if err := bi.CheckKeys(); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(file, b, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "\n%d draft rule(s) written to %s, all OFF:\n", len(res.Rules), file)
	for _, r := range all[len(all)-len(res.Rules):] {
		fmt.Fprintf(w, "  %-40s %s %s%s\n  %-40s %s\n", r.Key(), r.Method, r.PathPattern, r.Tool, "", effectUndo(r))
	}
	fmt.Fprintf(w, "\nRead them, then switch on the ones you want:\n  epimetheus ui --port 8790 --rules %s\nStart the proxy with --rules %s\n", *out, *out)
	return nil
}

func effectUndo(r *rules.Rule) string {
	if r.Compensate.Tool != "" {
		return "undo: tool " + r.Compensate.Tool + " " + r.Compensate.ArgsTemplate
	}
	return "undo: " + r.Compensate.Method + " " + r.Compensate.URLTemplate + " " + r.Compensate.BodyTemplate
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func readSpec(src string) ([]byte, error) {
	var r io.ReadCloser
	if strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://") {
		res, err := (&http.Client{Timeout: 3 * time.Minute}).Get(src)
		if err != nil {
			return nil, err
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			return nil, fmt.Errorf("%s: %s", src, res.Status)
		}
		r = res.Body
	} else {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		r = f
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, maxSpec+1))
	if len(b) > maxSpec {
		return nil, errors.New("the specification is larger than 50 MB")
	}
	return b, err
}

// gemini calls generateContent. The key travels only in a header of this request.
func gemini(base, model, key string) draft.Ask {
	return func(system, user string) (string, error) {
		part := func(s string) map[string]any { return map[string]any{"parts": []any{map[string]any{"text": s}}} }
		body, err := json.Marshal(map[string]any{"systemInstruction": part(system), "contents": []any{part(user)},
			"generationConfig": map[string]any{"responseMimeType": "application/json"}})
		if err != nil {
			return "", err
		}
		req, err := http.NewRequest("POST", strings.TrimRight(base, "/")+"/v1beta/models/"+model+":generateContent", bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", key)
		fmt.Fprintf(os.Stderr, "asking %s (%d KB of service description)...\n", model, len(user)/1024+1)
		noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		res, err := (&http.Client{Timeout: 5 * time.Minute, CheckRedirect: noRedirect}).Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		var out struct {
			Error      struct{ Message string }
			Candidates []struct {
				Content struct{ Parts []struct{ Text string } }
			}
		}
		derr := json.NewDecoder(io.LimitReader(res.Body, 10<<20)).Decode(&out)
		if res.StatusCode != 200 {
			return "", fmt.Errorf("Gemini answered %s: %s", res.Status, out.Error.Message)
		}
		if derr != nil || len(out.Candidates) == 0 {
			return "", errors.New("Gemini gave no answer; try again")
		}
		var s strings.Builder
		for _, p := range out.Candidates[0].Content.Parts {
			s.WriteString(p.Text)
		}
		return s.String(), nil
	}
}

// listTools starts an MCP server, asks for its tools and stops it.
func listTools(cmdline []string) ([]draft.Tool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdline[0], cmdline[1:]...)
	for _, kv := range proxy.ChildEnv() { // the server does not need the Gemini key
		if !strings.HasPrefix(kv, "GEMINI_API_KEY=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Stderr, cmd.WaitDelay = os.Stderr, 2*time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	outp, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	sc := bufio.NewScanner(outp)
	sc.Buffer(make([]byte, 64<<10), 10<<20)
	send := func(s string) { _, _ = io.WriteString(in, s+"\n") }
	result := func(id int) (json.RawMessage, error) {
		for sc.Scan() {
			var m struct {
				ID     json.RawMessage
				Method string
				Result json.RawMessage
			}
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			if m.Method != "" {
				if m.ID != nil {
					send(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"error":{"code":-32601,"message":"not supported"}}`)
				}
				continue
			}
			if string(m.ID) == fmt.Sprint(id) && m.Result != nil {
				return m.Result, nil
			}
		}
		return nil, errors.New("the MCP server did not answer")
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"epimetheus","version":"1"}}}`)
	if _, err := result(1); err != nil {
		return nil, err
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	var tools []draft.Tool
	cursor := ""
	for id := 2; id < 50; id++ {
		params, _ := json.Marshal(map[string]string{"cursor": cursor})
		if cursor == "" {
			params = []byte("{}")
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list","params":%s}`, id, params))
		r, err := result(id)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []draft.Tool `json:"tools"`
			NextCursor string       `json:"nextCursor"`
		}
		if err := json.Unmarshal(r, &page); err != nil {
			return nil, err
		}
		tools = append(tools, page.Tools...)
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	return tools, nil
}
