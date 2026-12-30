// Command epimetheus is the Epimetheus Transactional Agent Runtime CLI.
package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/notify"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/report"
	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/saga"
	"github.com/tony140600/epimetheus/internal/ui"
)

var version = "1.0.0"

const usage = `epimetheus — Transactional Agent Runtime (v%s)

Usage:
  epimetheus init                                   ask a few questions and write a ready-to-run isolated setup (Docker)
  epimetheus demo                                   try it now: fake GitHub, no account needed
  epimetheus proxy start [--port 8787] [--mode guarded|live] [--rules DIR] [--upstream name=url]
  epimetheus run [flags] -- <agent command...>      run an agent with auto-configured base URLs
  epimetheus mcp [flags] -- <mcp server command...> wrap an MCP stdio server
  epimetheus runs list | inspect <run> [--tree] [--json]
  epimetheus compare <run|branch> <run|branch>      calls, errors, tokens, cost side by side
  epimetheus fork <run|branch> --at-seq N --name NAME
  epimetheus replay <branch|run> [--from-seq N] [--override-model M] [--override-system FILE]
  epimetheus undo <run|branch> [--last N | --seq N] [--yes]   undo actions that have a stored inverse
  epimetheus rollback <run|branch> [--dry-run] [--apply] [--from-seq N]
  epimetheus report <run> [--json] [--suggest-rules]           coverage: what is gated / undoable / uncovered
  epimetheus approvals list | approve <id> [--grant 10m] [--set-body FILE] | reject <id> [--reason TEXT]
  epimetheus outbox list | cancel <id>
  epimetheus rules list | enable <id> | disable <id> [--rules DIR]   switch rules on and off
  epimetheus rules draft --name NAME --openapi FILE|URL --path P     ask Gemini for rules (they start off)
  epimetheus verify <run>          verify the ledger hash chain
  epimetheus ui [--port 8788] [--rules DIR]   web inspector, with the rule switches
Common flag: --data-dir DIR (default $EPIMETHEUS_DIR or ./.epimetheus)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	var err error
	proxy.SetApprovalKey(os.Getenv("EPIMETHEUS_APPROVAL_KEY"))
	args := os.Args[2:]
	switch os.Args[1] {
	case "proxy":
		if len(args) == 0 || args[0] != "start" {
			err = errors.New("usage: epimetheus proxy start [flags]")
		} else {
			err = cmdProxy(args[1:], false)
		}
	case "init":
		err = cmdInit(args)
	case "demo":
		err = cmdDemo(args)
	case "run":
		err = cmdRun(args)
	case "mcp":
		err = cmdMCP(args)
	case "runs":
		err = cmdRuns(args)
	case "fork":
		err = cmdFork(args)
	case "replay":
		err = cmdReplay(args)
	case "rollback":
		err = cmdRollback(args)
	case "undo":
		err = cmdUndo(args)
	case "compare":
		err = cmdCompare(args)
	case "report":
		err = cmdReport(args)
	case "approvals":
		err = cmdApprovals(args)
	case "outbox":
		err = cmdOutbox(args)
	case "verify":
		err = cmdVerify(args)
	case "notify":
		err = cmdNotify(os.Args[2:])
	case "unlock":
		err = cmdUnlock(os.Args[2:])
	case "keys":
		err = cmdKeys(os.Args[2:])
	case "rules":
		err = cmdRules(args)
	case "ui":
		err = cmdUI(args)
	case "version", "--version", "-v":
		fmt.Println("epimetheus", version)
	case "help", "--help", "-h":
		fmt.Printf(usage, version)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", os.Args[1], fmt.Sprintf(usage, version))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "epimetheus:", err)
		os.Exit(1)
	}
}

// ---------- flag helpers ----------

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

type common struct{ dataDir string }

func newFS(name string, c *common) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	def := os.Getenv("EPIMETHEUS_DIR")
	if def == "" {
		def = ".epimetheus"
	}
	fs.StringVar(&c.dataDir, "data-dir", def, "ledger directory")
	return fs
}

// parse supports flags interleaved with positionals and a trailing "-- cmd...".
func parse(fs *flag.FlagSet, args []string) (pos, rest []string, err error) {
	for i, a := range args {
		if a == "--" {
			args, rest = args[:i], args[i+1:]
			break
		}
	}
	for {
		if err = fs.Parse(args); err != nil {
			return
		}
		if fs.NArg() == 0 {
			return
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func openStore(dir string) (*ledger.Store, error) { return ledger.Open(dir) }

func logf(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s  %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(f, a...))
}

func parseUpstreams(list multi, onlyListed bool) (map[string]string, error) {
	defaults := proxy.DefaultUpstreams()
	m := proxy.DefaultUpstreams()
	if onlyListed {
		if len(list) == 0 {
			return nil, errors.New("--only-listed needs at least one --upstream, otherwise every call is blocked")
		}
		m = map[string]string{}
	}
	for _, kv := range list {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			v, ok = defaults[k], defaults[k] != "" // a well-known name needs no URL
		}
		if !ok || k == "" || !strings.HasPrefix(v, "http") {
			return nil, fmt.Errorf("--upstream expects name=https://host or a known name, got %q", kv)
		}
		m[k] = v
	}
	return m, nil
}

// ---------- proxy / run ----------

type proxyFlags struct {
	common
	host, mode, rulesPath, runName, attach, unknown, irreversible, notify, approverPub string
	port, uiPort                                                                       int
	hold, outbox                                                                       time.Duration
	pii, onlyListed                                                                    bool
	upstreams, websockets                                                              multi
	panel                                                                              *ui.Rules // for the built-in inspector: it can only switch rules off
}

func (p *proxyFlags) register(fs *flag.FlagSet, defPort, defUI int) {
	fs.StringVar(&p.host, "host", "127.0.0.1", "listen host")
	fs.IntVar(&p.port, "port", defPort, "proxy port")
	fs.IntVar(&p.uiPort, "ui-port", defUI, "web inspector port (0 = disabled)")
	fs.StringVar(&p.mode, "mode", "guarded", "guarded (policy gate) | live (record only)")
	fs.StringVar(&p.rulesPath, "rules", "", "directory or file with compensation rules (YAML/JSON)")
	fs.StringVar(&p.runName, "run-name", "", "human-friendly run name")
	fs.StringVar(&p.attach, "run", "", "attach to an existing run instead of creating one")
	fs.BoolVar(&p.onlyListed, "only-listed", false, "allow only the destinations given with --upstream; block every other provider")
	fs.StringVar(&p.unknown, "unknown-write", "hold", "policy for writes without a compensation rule: hold | allow")
	fs.StringVar(&p.irreversible, "irreversible", "hold", "irreversible calls (email, SMS, chat): hold for approval | delay (send after --outbox-delay unless canceled)")
	fs.DurationVar(&p.hold, "hold-timeout", 10*time.Minute, "max time a destructive call waits for approval")
	fs.DurationVar(&p.outbox, "outbox-delay", 60*time.Second, "grace window for irreversible calls")
	fs.StringVar(&p.notify, "notify-url", os.Getenv("EPIMETHEUS_NOTIFY_URL"), "webhook (Slack-compatible) notified when an approval is requested")
	fs.StringVar(&p.approverPub, "approver-pubkey", os.Getenv("EPIMETHEUS_APPROVER_PUBKEY"), "base64 ed25519 public key: only approvals signed with the matching private key (see `approvals keygen`) are honoured")
	fs.BoolVar(&p.pii, "scrub-pii", true, "also redact emails and card numbers")
	fs.Var(&p.upstreams, "upstream", "extra provider alias name=https://host (repeatable)")
}

func (p *proxyFlags) engine(st *ledger.Store, replay *proxy.ReplayCfg, meta map[string]string) (*proxy.Engine, error) {
	if err := proxy.SetApproverPublicKey(p.approverPub); err != nil {
		return nil, err
	}
	rs, err := rules.Load(p.rulesPath)
	if err != nil {
		return nil, err
	}
	if p.unknown != "hold" && p.unknown != "allow" {
		return nil, errors.New("--unknown-write must be hold or allow")
	}
	if p.mode != "guarded" && p.mode != "live" {
		return nil, errors.New("--mode must be guarded or live")
	}
	if p.irreversible != "hold" && p.irreversible != "delay" {
		return nil, errors.New("--irreversible must be hold or delay")
	}
	rs.UnknownWrite = p.unknown
	ups, err := parseUpstreams(p.upstreams, p.onlyListed)
	if err != nil {
		return nil, err
	}
	sw, err := switches(rs, p.dataDir, p.approverPub)
	if err != nil {
		return nil, err
	}
	if p.mode == "guarded" {
		warnOff(rs, sw)
		abs, _ := filepath.Abs(p.dataDir)
		p.panel = &ui.Rules{Set: rs, Switches: sw, WhyNot: "This inspector runs inside the proxy, so it can only switch rules off. To switch one on, run in a terminal:\nepimetheus ui --port 8790 --data-dir " + abs + rulesFlag(p.rulesPath)}
	}
	return proxy.New(proxy.Config{Store: st, Rules: rs, Switches: sw, Mode: p.mode, Upstreams: ups, HoldTimeout: p.hold, OutboxDelay: p.outbox, DelayIrreversible: p.irreversible == "delay",
		ScrubPII: p.pii, NotifyURL: p.notify, RunName: p.runName, RunID: p.attach, Replay: replay, Meta: meta, Logf: logf,
		AllowWebSocket: toSet(p.websockets)})
}

// serve starts the proxy (+UI) and blocks until ctx ends. It returns the bound address through ready.
// newToken returns a random per-process token for the inspector's state-changing requests.
func newToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func serve(ctx context.Context, p *proxyFlags, eng *proxy.Engine, st *ledger.Store, ready chan<- string) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", p.host, p.port))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: eng, ReadHeaderTimeout: 10 * time.Second}
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok && !tcp.IP.IsLoopback() {
		logf("WARNING: listening on %s, not only on loopback. The proxy has NO authentication: anyone who can reach this port can send requests through it using the credentials and upstreams you configured. Publish it only to networks you trust.", ln.Addr())
	}
	eng.Start(ctx)
	if p.uiPort > 0 {
		uln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p.uiPort))
		if err != nil {
			logf("web inspector disabled: %v", err)
		} else {
			tok := newToken()
			go func() {
				_ = (&http.Server{Handler: ui.Handler(st, tok, p.panel), ReadHeaderTimeout: 10 * time.Second}).Serve(uln)
			}()
			logf("web inspector  http://%s/#token=%s   (open this exact URL to approve from the browser; the token is not stored anywhere)", uln.Addr(), tok)
		}
	}
	if ready != nil {
		ready <- ln.Addr().String()
	}
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = srv.Shutdown(sc)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func sigCtx() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func banner(eng *proxy.Engine, addr string) {
	r, b := eng.Run(), eng.Branch()
	logf("epimetheus %s  mode=%s  run=%s  branch=%s", version, eng.Mode(), r.ID, b.ID)
	logf("proxy listening on http://%s   (point your agent's base URLs at http://%s/<provider>)", addr, addr)
	if eng.Mode() == "guarded" {
		if proxy.ApproverKeyRequired() {
			logf("approvals require the approver key (ed25519): this process holds only the public key, so there is no signing secret here for an agent to steal. Approve with `epimetheus approvals approve <id>` (asks for the key's passphrase); the inspector inside the proxy can only reject, the one from `epimetheus ui` can also approve")
		} else if proxy.ApprovalKeySet() {
			logf("approvals are signed (EPIMETHEUS_APPROVAL_KEY): decisions without a valid signature are ignored")
		} else {
			logf("WARNING: approvals are NOT signed. An agent that can read or write the data directory, or reach the inspector/CLI, can approve its own calls. Use an approver key (`epimetheus approvals keygen`, then --approver-pubkey) or run the agent where it cannot reach them.")
		}
		logf("held calls wait up to %s for a decision: the agent's HTTP client timeout must be longer, or it will give up first (the call is then ABANDONED, never executed)", eng.HoldTimeout())
	}
}

func cmdProxy(args []string, _ bool) error {
	var p proxyFlags
	fs := newFS("proxy start", &p.common)
	p.register(fs, 8787, 8788)
	var iport int
	var wait bool
	fs.BoolVar(&wait, "wait-unlock", false, "start closed and take the passphrase from `epimetheus unlock` (for containers)")
	var caOut string
	fs.IntVar(&iport, "intercept-port", 0, "PROTOTYPE: HTTPS_PROXY port that intercepts TLS for the --upstream hosts (needs --only-listed; 0 = off)")
	var ws multi
	fs.Var(&ws, "allow-websocket", "upstream name allowed to open WebSockets: each connection needs approval, messages are NOT inspected (repeatable)")
	fs.StringVar(&caOut, "ca-out", "", "where to write the public CA certificate the agent must trust (with --intercept-port)")
	if _, _, err := parse(fs, args); err != nil {
		return err
	}
	if iport != 0 && (!p.onlyListed || caOut == "") {
		return errors.New("--intercept-port needs --only-listed and --ca-out")
	}
	p.websockets = ws
	st, err := openStore(p.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if wait && proxy.HasKeys(st.Dir()) {
		if err := proxy.WaitUnlock(st, proxy.Socket()); err != nil {
			return err
		}
		logf("locked: every call is refused until `epimetheus unlock`")
	} else if err := unlockKeys(st); err != nil {
		return err
	}
	if _, e := os.Stat(filepath.Join(st.Dir(), "vault.key")); e == nil {
		logf("note: vault.key is a plain file here; `epimetheus keys protect` locks it with your passphrase")
	}
	eng, err := p.engine(st, nil, nil)
	if err != nil {
		return err
	}
	ctx, cancel := sigCtx()
	defer cancel()
	go notify.Watch(ctx, st, 2*time.Second, notify.Alerter(st.Dir(), p.rulesPath), notify.Desktop)
	if iport != 0 {
		if err := startInterceptor(ctx, &p, eng, iport, caOut, cancel); err != nil {
			return err
		}
	}
	ready := make(chan string, 1)
	go func() { banner(eng, <-ready) }()
	return serve(ctx, &p, eng, st, ready)
}

func cmdRun(args []string) error {
	var p proxyFlags
	fs := newFS("run", &p.common)
	p.register(fs, 0, 0)
	var envs multi
	fs.Var(&envs, "env", "extra env var for the agent, NAME=VALUE; {proxy} expands to the proxy URL, e.g. SUPABASE_URL={proxy}/supabase (repeatable)")
	_, cmdline, err := parse(fs, args)
	if err != nil {
		return err
	}
	for _, kv := range envs {
		if !strings.Contains(kv, "=") || strings.HasPrefix(kv, "=") {
			return fmt.Errorf("--env %q: expected NAME=VALUE", kv)
		}
	}
	if len(cmdline) == 0 {
		return errors.New("usage: epimetheus run [flags] -- <command...>")
	}
	st, err := openStore(p.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if p.runName == "" {
		p.runName = cmdline[0]
	}
	if err := unlockKeys(st); err != nil {
		return err
	}
	eng, err := p.engine(st, nil, nil)
	if err != nil {
		return err
	}
	ctx, cancel := sigCtx()
	defer cancel()
	go notify.Watch(ctx, st, 2*time.Second, notify.Alerter(st.Dir(), p.rulesPath), notify.Desktop)
	ready := make(chan string, 1)
	srvErr := make(chan error, 1)
	go func() { srvErr <- serve(ctx, &p, eng, st, ready) }()
	var addr string
	select {
	case addr = <-ready:
	case err := <-srvErr:
		return err
	}
	banner(eng, addr)
	base := "http://" + addr
	c := exec.CommandContext(ctx, cmdline[0], cmdline[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	extra := []string{"EPIMETHEUS_HOLD_TIMEOUT=" + eng.HoldTimeout().String()}
	for _, kv := range envs {
		extra = append(extra, strings.ReplaceAll(kv, "{proxy}", base))
	}
	c.Env = append(proxy.ChildEnv(extra...),
		"EPIMETHEUS_PROXY_URL="+base, "EPIMETHEUS_RUN_ID="+eng.Run().ID, "EPIMETHEUS_BRANCH_ID="+eng.Branch().ID,
		fmt.Sprintf("EPIMETHEUS_SEED=%d", eng.Run().Seed), "EPIMETHEUS_CLOCK_URL="+base+"/_epimetheus/clock",
		"OPENAI_BASE_URL="+base+"/openai/v1", "ANTHROPIC_BASE_URL="+base+"/anthropic",
		"GITHUB_API_URL="+base+"/github")
	logf("env for the agent: OPENAI_BASE_URL, ANTHROPIC_BASE_URL, GITHUB_API_URL%s — SDKs may ignore them; point other clients at %s/<provider> yourself", envNames(envs), base)
	runErr := c.Run()
	st.Flush()
	if n := len(st.Events(eng.Branch().ID)); n == 0 {
		logf("WARNING: the agent made NO calls through the proxy. Its SDK probably ignores the base-URL environment variables: nothing was gated or recorded. Configure its base URL explicitly (see docs/INTEGRATION.md, \"Base URLs\").")
	}
	logf("run finished: %s — inspect with `epimetheus runs inspect %s --tree`", eng.Run().ID, eng.Run().ID)
	cancel()
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		st.Close()
		os.Exit(ee.ExitCode())
	}
	return runErr
}

func cmdMCP(args []string) error {
	var p proxyFlags
	fs := newFS("mcp", &p.common)
	p.register(fs, 0, 0)
	var rb string
	var until int
	fs.StringVar(&rb, "replay", "", "replay branch: serve recorded calls from this branch")
	fs.IntVar(&until, "from-seq", 0, "replay cached calls up to this seq")
	_, cmdline, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(cmdline) == 0 {
		return errors.New("usage: epimetheus mcp [flags] -- <mcp server command...>")
	}
	st, err := openStore(p.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := unlockKeys(st); err != nil {
		logf("keys stay locked, so undo will not be available: %v", err)
	}
	var rc *proxy.ReplayCfg
	if rb != "" {
		_, br, err := st.ResolveRef(rb)
		if err != nil {
			return err
		}
		rc = &proxy.ReplayCfg{BranchID: br.ID, UntilSeq: until, Strict: true}
	}
	mc, _ := json.Marshal(cmdline)
	eng, err := p.engine(st, rc, map[string]string{"mcp_cmd": string(mc)})
	if err != nil {
		return err
	}
	logf("epimetheus mcp  mode=%s run=%s", eng.Mode(), eng.Run().ID)
	ctx, cancel := sigCtx()
	defer cancel()
	eng.Start(ctx)
	return eng.MCPWrap(ctx, cmdline, os.Stdin, os.Stdout)
}

// ---------- inspection ----------

func resolve(st *ledger.Store, ref string) (*ledger.Run, *ledger.Branch, error) {
	return st.ResolveRef(ref)
}

func cmdRuns(args []string) error {
	var c common
	fs := newFS("runs", &c)
	limit := fs.Int("limit", 20, "max rows")
	tree := fs.Bool("tree", false, "print the event tree")
	asJSON := fs.Bool("json", false, "JSON output")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: epimetheus runs list | inspect <run>")
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	switch pos[0] {
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "RUN\tNAME\tSTATUS\tBRANCHES\tEVENTS\tCREATED")
		for i, r := range st.Runs() {
			if i >= *limit {
				break
			}
			n := 0
			bs := st.Branches(r.ID)
			for _, b := range bs {
				n += len(st.Events(b.ID))
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n", r.ID, r.Name, r.Label(), len(bs), n, r.CreatedAt.Local().Format("2006-01-02 15:04:05"))
		}
		return tw.Flush()
	case "inspect":
		if len(pos) < 2 {
			return errors.New("usage: epimetheus runs inspect <run> [--tree]")
		}
		run, _, err := resolve(st, pos[1])
		if err != nil {
			return err
		}
		if *asJSON {
			out := map[string]any{"run": run}
			bs := map[string]any{}
			for _, b := range st.Branches(run.ID) {
				bs[b.Name] = map[string]any{"branch": b, "events": st.Events(b.ID)}
			}
			out["branches"] = bs
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			return e.Encode(out)
		}
		fmt.Printf("%s  %s  [%s]  seed=%d  epoch=%s\n", run.ID, run.Name, run.Label(), run.Seed, run.Epoch.Format(time.RFC3339))
		bs := st.Branches(run.ID)
		for bi, b := range bs {
			last := bi == len(bs)-1
			pre, cont := "├─", "│  "
			if last {
				pre, cont = "└─", "   "
			}
			extra := ""
			if b.ParentBranch != "" {
				extra = fmt.Sprintf("  (forked from %s at seq %d)", b.ParentBranch, b.ForkSeq)
			}
			fmt.Printf("%s ⎇ %s  %s%s\n", pre, b.Name, b.ID, extra)
			evs := st.Events(b.ID)
			for _, ev := range evs {
				if !*tree && len(evs) > 50 && ev.Seq > b.ForkSeq+50 {
					fmt.Printf("%s   … %d more (use --tree)\n", cont, len(evs))
					break
				}
				comp := ""
				if ev.Compensation != nil {
					comp = " ↩" + ev.Compensation.Status
				}
				fmt.Printf("%s   #%-3d %-22s %-17s %-6s %s%s → %d %dms%s\n", cont, ev.Seq, ev.Kind, ev.EffectClass, ev.Metadata.Method,
					ev.Metadata.Provider, ev.Metadata.Path, ev.Metadata.StatusCode, ev.Metadata.LatencyMS, comp)
			}
		}
		return nil
	}
	return fmt.Errorf("unknown runs subcommand %q", pos[0])
}

func cmdFork(args []string) error {
	var c common
	fs := newFS("fork", &c)
	at := fs.Int("at-seq", -1, "event seq to fork from")
	name := fs.String("name", "", "branch name")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *at < 0 {
		return errors.New("usage: epimetheus fork <run|branch> --at-seq N --name NAME")
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	run, br, err := resolve(st, pos[0])
	if err != nil {
		return err
	}
	nb, err := st.Fork(run.ID, br.ID, *at, *name)
	if err != nil {
		return err
	}
	st.Flush()
	fmt.Printf("forked %s at seq %d → branch %q (%s)\n", br.Name, *at, nb.Name, nb.ID)
	return nil
}

func cmdReplay(args []string) error {
	var p proxyFlags
	fs := newFS("replay", &p.common)
	p.register(fs, 8787, 8788)
	from := fs.Int("from-seq", -1, "serve events with seq <= N from the ledger, go live after")
	name := fs.String("name", "", "name for the auto-created fork (when replaying a run)")
	om := fs.String("override-model", "", "replace the model of live LLM calls")
	osys := fs.String("override-system", "", "file with a replacement system prompt for live LLM calls")
	strict := fs.Bool("strict", true, "fail with 409 when the agent diverges from recorded history")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: epimetheus replay <branch|run> [--from-seq N] [--override-model M]")
	}
	st, err := openStore(p.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	run, br, err := resolve(st, pos[0])
	if err != nil {
		return err
	}
	if br.ParentBranch == "" { // main branch: auto-fork
		if *from < 0 {
			return errors.New("replaying a run requires --from-seq N (a fork is created at N)")
		}
		n := *name
		if n == "" {
			n = fmt.Sprintf("replay-%d-%s", *from, time.Now().Format("150405"))
		}
		if br, err = st.Fork(run.ID, br.ID, *from, n); err != nil {
			return err
		}
	} else if *from >= 0 && *from != br.ForkSeq {
		return fmt.Errorf("branch %q forks at seq %d; --from-seq must match (or omit it)", br.Name, br.ForkSeq)
	}
	rc := &proxy.ReplayCfg{BranchID: br.ID, UntilSeq: br.ForkSeq, Strict: *strict, OverrideModel: *om}
	if *osys != "" {
		b, err := os.ReadFile(*osys)
		if err != nil {
			return err
		}
		rc.OverrideSystem = string(b)
	}
	eng, err := p.engine(st, rc, nil)
	if err != nil {
		return err
	}
	ctx, cancel := sigCtx()
	defer cancel()
	ready := make(chan string, 1)
	go func() {
		a := <-ready
		banner(eng, a)
		logf("REPLAY branch=%q: seq<=%d answered from ledger (zero cost, no side effects); seq>%d live%s", br.Name, rc.UntilSeq, rc.UntilSeq,
			map[bool]string{true: " with model override " + *om}[*om != ""])
		logf("now re-run your agent against the proxy")
	}()
	return serve(ctx, &p, eng, st, ready)
}

func cmdRollback(args []string) error {
	var c common
	fs := newFS("rollback", &c)
	dry := fs.Bool("dry-run", false, "only print the plan (default behaviour)")
	apply := fs.Bool("apply", false, "execute the compensations")
	from := fs.Int("from-seq", 0, "compensate events with seq >= N")
	asJSON := fs.Bool("json", false, "JSON output")
	old := fs.Bool("allow-unsealed", false, "also run undos recorded before this version (check the plan first)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: epimetheus rollback <run|branch> [--dry-run] [--apply] [--from-seq N]")
	}
	if *dry && *apply {
		return errors.New("--dry-run and --apply are mutually exclusive")
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	run, br, err := resolve(st, pos[0])
	if err != nil {
		return err
	}
	ctx, cancel := sigCtx()
	defer cancel()
	if *apply {
		if err := unlockKeys(st); err != nil {
			return err
		}
	}
	rep, err := saga.Rollback(ctx, st, run, br, saga.Options{AllowUnsealed: *old, FromSeq: *from, Apply: *apply, Logf: logf})
	if err != nil {
		return err
	}
	if *asJSON {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(rep)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tACTION\tSTATUS\tCOMPENSATION\tDETAIL")
	for _, it := range rep.Items {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s %s\t%s\n", it.Seq, it.Action, it.Status, it.Method, it.Target, it.Detail)
	}
	tw.Flush()
	fmt.Printf("\nbranch %s: %s", br.Name, rep.Status)
	if !*apply && len(rep.Items) > 0 {
		fmt.Print("  (dry-run — nothing executed; add --apply to run the compensations in LIFO order)")
	}
	fmt.Println()
	if *apply && rep.Status == "PARTIAL_ROLLBACK" {
		os.Exit(3)
	}
	return nil
}

func cmdApprovals(args []string) error {
	var c common
	fs := newFS("approvals", &c)
	reason := fs.String("reason", "", "reason (reject)")
	setBody := fs.String("set-body", "", "file replacing the request body (approve with modification)")
	all := fs.Bool("all", false, "include decided approvals")
	grant := fs.Duration("grant", 0, "approve: also auto-approve identical requests of this run for this long, never for email/SMS/chat (e.g. 10m)")
	keyPath := fs.String("approver-key", os.Getenv("EPIMETHEUS_APPROVER_KEY"), "encrypted approver private key file (default: "+proxy.DefaultApproverKeyPath()+")")
	pubKey := fs.String("approver-pubkey", os.Getenv("EPIMETHEUS_APPROVER_PUBKEY"), "base64 ed25519 public key the proxy trusts (used to flag untrusted approvals in `list`)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: epimetheus approvals list | approve <id> | reject <id> | keygen")
	}
	if pos[0] == "keygen" {
		return approverKeygen(*keyPath)
	}
	if err := proxy.SetApproverPublicKey(*pubKey); err != nil {
		return err
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	switch pos[0] {
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "APPROVAL\tSTATUS\tSEQ\tCALL\tREASON\tAGE")
		for _, a := range st.Approvals() {
			if a.Status != "PENDING" && !*all {
				continue
			}
			status := a.Status
			if !proxy.DecisionTrusted(a) {
				status = "APPROVED(unsigned,ignored)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s %s\t%s\t%s\n", a.ID, status, a.Seq, printable(a.Method), printable(a.Target), printable(a.Reason), time.Since(a.CreatedAt).Round(time.Second))
		}
		return tw.Flush()
	case "approve", "reject":
		if len(pos) != 2 {
			return fmt.Errorf("usage: epimetheus approvals %s <approval_id>", pos[0])
		}
		status, body := "APPROVED", ""
		if pos[0] == "reject" {
			status = "REJECTED"
		}
		if status == "APPROVED" {
			// Show what is about to be signed, not only its ID.
			if a := st.Approval(pos[1]); a != nil {
				fmt.Printf("%s %s\n%s\n%s\n", printable(a.Method), printable(a.Target), printable(a.Reason), printable(a.Preview))
			}
			if err := loadApprover(*keyPath); err != nil {
				return err
			}
		}
		if *setBody != "" {
			b, err := os.ReadFile(*setBody)
			if err != nil {
				return err
			}
			body = string(b)
		}
		if err := proxy.Decide(st, pos[1], status, *reason, body, *grant); err != nil {
			return err
		}
		fmt.Printf("%s %s\n", pos[1], strings.ToLower(status))
		if status == "APPROVED" && !proxy.ApprovalKeySet() && !proxy.HasApproverSigner() {
			fmt.Fprintln(os.Stderr, "note: this approval is unsigned; if the proxy requires signed approvals (EPIMETHEUS_APPROVAL_KEY or --approver-pubkey) it will be ignored")
		}
		return nil
	}
	return fmt.Errorf("unknown approvals subcommand %q", pos[0])
}

// printable keeps text written by an agent from moving the cursor or hiding lines.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
}

func cmdOutbox(args []string) error {
	var c common
	fs := newFS("outbox", &c)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: epimetheus outbox list | cancel <id>")
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	switch pos[0] {
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "OUTBOX\tSTATUS\tCALL\tDISPATCH IN")
		for _, o := range st.Outboxes() {
			fmt.Fprintf(tw, "%s\t%s\t%s %s\t%s\n", o.ID, o.Status, o.Method, o.URL, time.Until(o.DispatchAt).Round(time.Second))
		}
		return tw.Flush()
	case "cancel":
		if len(pos) != 2 {
			return errors.New("usage: epimetheus outbox cancel <id>")
		}
		if err := proxy.CancelOutbox(st, pos[1]); err != nil {
			return err
		}
		fmt.Println(pos[1], "canceled")
		return nil
	}
	return fmt.Errorf("unknown outbox subcommand %q", pos[0])
}

func cmdVerify(args []string) error {
	var c common
	fs := newFS("verify", &c)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: epimetheus verify <run>")
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	run, _, err := resolve(st, pos[0])
	if err != nil {
		return err
	}
	n, err := st.Verify(run.ID)
	if err != nil {
		return fmt.Errorf("INTEGRITY FAILURE after %d records: %w", n, err)
	}
	fmt.Printf("ok: %d records, hash chain intact\n", n)
	return nil
}

func cmdUI(args []string) error {
	var c common
	fs := newFS("ui", &c)
	port := fs.Int("port", 8788, "port")
	rulesPath := fs.String("rules", "", "your rules (the same as given to the proxy)")
	browse := fs.Bool("open", false, "open the inspector in the browser")
	if _, _, err := parse(fs, args); err != nil {
		return err
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	// This process does not know how the proxy was started. If an approver key exists,
	// refuse to approve from the browser: the proxy would ignore an unsigned approval.
	pub := os.Getenv("EPIMETHEUS_APPROVER_PUBKEY")
	keyPath := os.Getenv("EPIMETHEUS_APPROVER_KEY")
	if keyPath == "" {
		keyPath = proxy.DefaultApproverKeyPath()
	}
	if pub == "" {
		pub = proxy.ApproverPublicKeyFromFile(keyPath)
	}
	if err := proxy.SetApproverPublicKey(pub); err != nil {
		return err
	}
	rs, err := rules.Load(*rulesPath)
	if err != nil {
		return err
	}
	sw, err := switches(rs, c.dataDir, pub)
	if err != nil {
		return err
	}
	panel := &ui.Rules{Set: rs, Switches: sw, KeyPath: keyPath, Pub: pub}
	if proxy.ApproverPublicKeyFromFile(keyPath) == "" {
		panel.KeyPath, panel.WhyNot = "", "No approver key found: rules can only be switched off. Create one with `epimetheus approvals keygen`."
	}
	if st, err := os.Stat(*rulesPath); err == nil && st.IsDir() {
		panel.Draft = drafter(*rulesPath)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		return fmt.Errorf("%w (the proxy's own inspector may be using this port: try --port 8790)", err)
	}
	tok := newToken()
	note := "open this exact URL to approve from the browser"
	if proxy.ApproverKeyRequired() {
		note = "approver key found: approving and switching rules on ask for your passphrase"
	}
	url := fmt.Sprintf("http://%s/#token=%s", ln.Addr(), tok)
	ticket := ""
	if *browse {
		ticket = newToken()
	}
	logf("web inspector  %s   (%s; the token is not stored anywhere)", url, note)
	if *browse {
		opener := "xdg-open"
		if runtime.GOOS == "darwin" {
			opener = "open"
		}
		if err := exec.Command(opener, fmt.Sprintf("http://%s/#once=%s", ln.Addr(), ticket)).Start(); err != nil {
			logf("could not open the browser: %v", err)
		}
	}
	srv := &http.Server{Handler: ui.WithTicket(ui.Handler(st, tok, panel), tok, ticket), ReadHeaderTimeout: 10 * time.Second}
	ctx, cancel := sigCtx()
	defer cancel()
	go func() { <-ctx.Done(); _ = srv.Close() }()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func cmdUndo(args []string) error {
	var c common
	fs := newFS("undo", &c)
	last := fs.Int("last", 0, "undo the N most recent undoable actions")
	seq := fs.Int("seq", 0, "undo only the action at this seq")
	yes := fs.Bool("yes", false, "execute (without it, only the plan is shown)")
	old := fs.Bool("allow-unsealed", false, "also run undos recorded before this version (check the plan first)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: epimetheus undo <run|branch> [--last N | --seq N] [--yes]")
	}
	if *last > 0 && *seq > 0 {
		return errors.New("--last and --seq are mutually exclusive")
	}
	if *last == 0 && *seq == 0 {
		*last = 1 // `epimetheus undo <run>` = "undo the last thing the agent did"
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	run, br, err := resolve(st, pos[0])
	if err != nil {
		return err
	}
	ctx, cancel := sigCtx()
	defer cancel()
	if *yes {
		if err := unlockKeys(st); err != nil {
			return err
		}
	}
	rep, err := saga.Rollback(ctx, st, run, br, saga.Options{AllowUnsealed: *old, Last: *last, OnlySeq: *seq, Apply: *yes, Logf: logf})
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tWAS\tUNDO\tSTATUS\tDETAIL")
	for _, it := range rep.Items {
		fmt.Fprintf(tw, "%d\t%s\t%s %s\t%s\t%s\n", it.Seq, it.Original, it.Method, it.Target, it.Status, it.Detail)
	}
	tw.Flush()
	for _, it := range rep.Items {
		if it.Body != "" {
			fmt.Printf("seq %d would send: %s\n", it.Seq, printable(it.Body))
		}
	}
	switch {
	case len(rep.Items) == 0:
		fmt.Println("\nnothing to undo")
	case !*yes:
		fmt.Println("\nplan only — re-run with --yes to execute")
	default:
		fmt.Printf("\n%s\n", rep.Status)
		if rep.Status == "PARTIAL_ROLLBACK" {
			os.Exit(3)
		}
	}
	return nil
}

func cmdReport(args []string) error {
	var c common
	fs := newFS("report", &c)
	asJSON := fs.Bool("json", false, "JSON output")
	suggest := fs.Bool("suggest-rules", false, "print a YAML skeleton for every uncovered endpoint")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: epimetheus report <run> [--json] [--suggest-rules]")
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	run, _, err := resolve(st, pos[0])
	if err != nil {
		return err
	}
	r := report.Build(st, run)
	if *suggest {
		fmt.Print(report.SuggestRules(r))
		return nil
	}
	if *asJSON {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(r)
	}
	fmt.Printf("Coverage report — %s (%s)\n\n", run.Name, run.ID)
	fmt.Printf("  calls            %d  (reads %d, LLM %d, tokens %d in / %d out)\n", r.Calls, r.Reads, r.LLMCalls, r.TokensIn, r.TokensOut)
	fmt.Printf("  writes           %d\n", r.Writes)
	fmt.Printf("  undoable         %d  (%.0f%% of writes: inverse action recorded)\n", r.UndoReady, r.UndoReadyPct)
	fmt.Printf("  gated            %d  (destructive: approval required — held, or would be in guarded mode)\n", r.Gated)
	fmt.Printf("  irreversible     %d  (cannot be undone: held for approval)\n", r.Outboxed)
	fmt.Printf("  UNCOVERED        %d  (%.0f%% of writes: no compensation rule — held by default)\n\n", r.Uncovered, r.UncoveredPct)
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "COVERED\tCOUNT\tUNDOABLE\tCLASS\tCALL")
	for _, g := range r.Groups {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s %s%s\n", map[bool]string{true: "yes", false: "NO"}[g.Covered], g.Count, g.Undoable, g.Effect(), g.Method, g.Provider, g.Path)
	}
	tw.Flush()
	if r.Uncovered > 0 {
		fmt.Printf("\nnext: epimetheus report %s --suggest-rules > rules/%s.yaml\n", pos[0], "suggested")
	}
	return nil
}

func envNames(envs multi) string {
	var n []string
	for _, kv := range envs {
		n = append(n, strings.SplitN(kv, "=", 2)[0])
	}
	if len(n) == 0 {
		return ""
	}
	return ", " + strings.Join(n, ", ")
}

// loadApprover decrypts the approver private key (if one is configured or present at the default
// path) so that Decide signs the approval. Missing key file = unsigned/HMAC-only operation.
func loadApprover(path string) error {
	explicit := path != ""
	if path == "" {
		path = proxy.DefaultApproverKeyPath()
	}
	if _, err := os.Stat(path); err != nil {
		if explicit {
			return err
		}
		return nil
	}
	pass, err := readSecret("Approver key passphrase: ")
	if err != nil {
		return err
	}
	k, err := proxy.LoadApproverKey(path, pass)
	if err != nil {
		return err
	}
	proxy.SetApproverSigner(k)
	if !proxy.ApproverKeyRequired() {
		// Decide must treat unsigned approvals already in the store as untrusted.
		return proxy.SetApproverPublicKey(base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey)))
	}
	return nil
}

func approverKeygen(path string) error {
	if path == "" {
		path = proxy.DefaultApproverKeyPath()
	}
	p1, err := readSecret("New approver key passphrase: ")
	if err != nil {
		return err
	}
	if len(p1) < 12 {
		return errors.New("use a passphrase of at least 12 characters: the key file can be brute-forced offline by anyone who can read it")
	}
	p2, err := readSecret("Repeat passphrase: ")
	if err != nil {
		return err
	}
	if p1 != p2 {
		return errors.New("passphrases differ")
	}
	pub, err := proxy.GenerateApproverKey(path, p1)
	if err != nil {
		return err
	}
	fmt.Printf("private key (encrypted): %s\npublic key: %s\n\nStart the proxy with:\n  epimetheus proxy start --approver-pubkey %s ...\nand approve with:\n  epimetheus approvals approve <id>\n", path, pub, pub)
	return nil
}

// readSecret reads a passphrase from the controlling terminal without echo. For automation only,
// EPIMETHEUS_APPROVER_PASSPHRASE can supply it (it is never passed on to the agent).
func readSecret(prompt string) (string, error) {
	if v := os.Getenv("EPIMETHEUS_APPROVER_PASSPHRASE"); v != "" {
		return v, nil
	}
	return readHidden(prompt)
}

// readHidden reads a line from the controlling terminal without echo.
func readHidden(prompt string) (string, error) {
	in, out := os.Stdin, os.Stderr
	tty, terr := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if terr == nil {
		defer tty.Close()
		in, out = tty, tty
	}
	fmt.Fprint(out, prompt)
	if terr == nil {
		off := exec.Command("stty", "-echo")
		off.Stdin = tty
		if off.Run() == nil {
			defer func() {
				on := exec.Command("stty", "echo")
				on.Stdin = tty
				_ = on.Run()
				fmt.Fprintln(out)
			}()
		}
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func toSet(list []string) map[string]bool {
	m := map[string]bool{}
	for _, v := range list {
		m[v] = true
	}
	return m
}
