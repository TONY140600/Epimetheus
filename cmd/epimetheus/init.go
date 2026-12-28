package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/tony140600/epimetheus/internal/proxy"
)

// asker reads one answer; secret answers are not echoed.
type asker func(prompt string, secret bool) (string, error)

type initService struct {
	url     string
	secrets []string // environment variables; the ones in plain are echoed
}

var initServices = map[string]initService{
	"github":    {"https://api.github.com", []string{"GITHUB_TOKEN", "REPO"}},
	"gemini":    {"https://generativelanguage.googleapis.com", []string{"GEMINI_API_KEY"}},
	"anthropic": {"https://api.anthropic.com", []string{"ANTHROPIC_API_KEY"}},
	"openai":    {"https://api.openai.com", []string{"OPENAI_API_KEY"}},
	"supabase":  {"", []string{"SUPABASE_URL", "SUPABASE_KEY"}},
}

var (
	plainVars = map[string]bool{"REPO": true, "SUPABASE_URL": true}
	repoRe    = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	hostRe    = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)
	nameRe    = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
)

// cmdInit asks a few questions and writes a ready-to-run isolated setup.
func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dir := fs.String("dir", "epimetheus-setup", "folder to write the setup into")
	source := fs.String("source", ".", "Epimetheus source folder (used to build the image)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	in := bufio.NewReader(os.Stdin)
	ask := func(prompt string, secret bool) (string, error) {
		if secret {
			v, err := readHidden(prompt)
			return strings.TrimSpace(v), err
		}
		fmt.Print(prompt)
		v, err := in.ReadString('\n')
		if err != nil && v == "" {
			return "", err
		}
		return strings.TrimSpace(v), nil
	}
	keyPath := proxy.DefaultApproverKeyPath()
	pub := proxy.ApproverPublicKeyFromFile(keyPath)
	if pub == "" {
		fmt.Println("First, an approver key. You will need its passphrase to approve dangerous actions.")
		if err := approverKeygen(keyPath); err != nil {
			return err
		}
		pub = proxy.ApproverPublicKeyFromFile(keyPath)
	}
	mode, err := chooseMode(ask)
	if err != nil {
		return err
	}
	if mode == "mac" {
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		_, err = writeMacSetup(*dir, bin, pub, ask)
		return err
	}
	out, err := writeSetup(*dir, *source, pub, ask)
	if err != nil {
		return err
	}
	if err := writeMode(out, mode); err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		bin = "epimetheus"
	}
	data := filepath.Join(out, "epimetheus-data")
	fmt.Printf("\nReady: %s\n\n  cd %s\n  docker compose up --build -d\n  docker compose exec agent sh      # then start your agent in /app\n\n", out, strconv.Quote(out))
	for _, c := range []string{"approvals list", "approvals approve <id>", "undo <run>"} {
		fmt.Printf("  %s %s --data-dir %s\n", strconv.Quote(bin), c, strconv.Quote(data))
	}
	a, err := ask("\nStart it now? [y/N] ", false)
	if err != nil || !strings.EqualFold(a, "y") {
		return nil
	}
	c := exec.Command("docker", "compose", "up", "--build", "-d")
	c.Dir, c.Stdout, c.Stderr = out, os.Stdout, os.Stderr
	return c.Run()
}

func readEnvFile(path string) map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(path)
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && !strings.HasPrefix(k, "#") {
			m[k] = strings.Trim(v, `"'`)
		}
	}
	return m
}

// until repeats a question until check accepts the answer (three attempts).
func until(ask asker, prompt string, secret bool, check func(string) error) (string, error) {
	for range 3 {
		v, err := ask(prompt, secret)
		if err != nil {
			return "", err
		}
		if err = check(v); err == nil {
			return v, nil
		}
		fmt.Println("  " + err.Error())
	}
	return "", errors.New("too many invalid answers, nothing was written")
}

func writeSetup(dir, source, pub string, ask asker) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(source, "Dockerfile")); err != nil {
		return "", errors.New("run this from the Epimetheus folder, or pass --source")
	}
	env := readEnvFile(filepath.Join(dir, ".env")) // a second run keeps what is there

	var services []string
	if _, err := until(ask, "Services (github, gemini, anthropic, openai, supabase), comma separated [github]: ", false, func(v string) error {
		if v == "" {
			v = "github"
		}
		services = nil
		for _, s := range strings.Split(strings.ToLower(v), ",") {
			s = strings.TrimSpace(s)
			if _, ok := initServices[s]; !ok {
				return fmt.Errorf("unknown service %q", s)
			}
			if !slices.Contains(services, s) {
				services = append(services, s)
			}
		}
		return nil
	}); err != nil {
		return "", err
	}
	upstreams := map[string]string{}
	if _, err := until(ask, "Other hosts as name=host (unknown writes will wait for you), empty for none: ", false, func(v string) error {
		clear(upstreams)
		for _, kv := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
			name, host, ok := strings.Cut(strings.ToLower(kv), "=")
			if _, known := initServices[name]; !ok || known || !nameRe.MatchString(name) || !hostRe.MatchString(host) {
				return fmt.Errorf("%q: write it as name=api.example.com, with a name not in the list above", kv)
			}
			upstreams[name] = "https://" + host
		}
		return nil
	}); err != nil {
		return "", err
	}

	for _, s := range services {
		for _, key := range initServices[s].secrets {
			hint := ""
			if env[key] != "" {
				hint = " (Enter keeps the saved one)"
			}
			v, err := until(ask, key+hint+": ", !plainVars[key], func(v string) error {
				if v == "" {
					v = env[key]
				}
				switch {
				case v == "":
					return errors.New("a value is required")
				case strings.ContainsAny(v, "'\"\r\n "):
					return errors.New("no spaces or quotes")
				case key == "REPO" && !repoRe.MatchString(v):
					return errors.New("write it as owner/name")
				case key == "SUPABASE_URL" && !hostRe.MatchString(strings.TrimRight(strings.TrimPrefix(v, "https://"), "/")):
					return errors.New("write it as https://xxxx.supabase.co")
				}
				return nil
			})
			if err != nil {
				return "", err
			}
			if v != "" {
				env[key] = v
			}
		}
		if s == "supabase" {
			upstreams[s] = strings.TrimRight(env["SUPABASE_URL"], "/")
		} else {
			upstreams[s] = initServices[s].url
		}
	}

	var lang string
	if _, err := until(ask, "Agent language, python or node [python]: ", false, func(v string) error {
		lang = strings.ToLower(v)
		if lang == "" {
			lang = "python"
		}
		if lang != "python" && lang != "node" {
			return errors.New("python or node")
		}
		return nil
	}); err != nil {
		return "", err
	}
	def := filepath.Join(source, "examples", "gemini-agent")
	if lang == "node" {
		def = filepath.Join(source, "examples", "intercept")
	}
	var code string
	if _, err := until(ask, "Folder with your agent's code ["+def+"]: ", false, func(v string) error {
		if v == "" {
			v = def
		}
		if code, err = filepath.Abs(v); err != nil {
			return err
		}
		if st, err := os.Stat(code); err != nil || !st.IsDir() {
			return errors.New("that folder does not exist")
		}
		// The agent must not see the setup: .env, ledger and vault live there.
		if rel, err := filepath.Rel(code, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errors.New("that folder contains the setup folder with your secrets; choose the agent's own folder")
		}
		return secretsIn(code)
	}); err != nil {
		return "", err
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var dotenv strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&dotenv, "%s='%s'\n", k, env[k])
	}
	for name, content := range map[string]string{
		".env": dotenv.String(), ".gitignore": "*\n",
		"docker-compose.yml": composeFile(source, code, pub, lang, services, upstreams),
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			return "", err
		}
		if err := os.Chmod(p, 0o600); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// yq quotes a string for YAML; "$$" stops Compose from reading it as a variable.
func yq(s string) string { return strconv.Quote(strings.ReplaceAll(s, "$", "$$")) }

func composeFile(source, code, pub, lang string, services []string, upstreams map[string]string) string {
	names := make([]string, 0, len(upstreams))
	for n := range upstreams {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, `# Written by "epimetheus init"; running it again rewrites this file.
services:
  epimetheus:
    build: %s
    command: [proxy, start, --host, 0.0.0.0, --ui-port, "0", --mode, guarded, --hold-timeout, 10m,
      --approver-pubkey, %s, --only-listed, --wait-unlock,
`, yq(source), yq(pub))
	for _, n := range names {
		fmt.Fprintf(&b, "      --upstream, %s,\n", yq(n+"="+upstreams[n]))
	}
	image := "python:3.13-alpine"
	if lang == "node" {
		image = "node:24-alpine"
	}
	fmt.Fprintf(&b, `      --intercept-port, "8789", --ca-out, /ca/epimetheus-ca.pem]
    volumes:
      - ./epimetheus-data:/data
      - ca:/ca
    networks: [agent_net, egress]
    restart: unless-stopped

  agent:
    image: %s
    command: [sleep, infinity]
    working_dir: /app
    environment:
      HTTPS_PROXY: http://epimetheus:8789
      https_proxy: http://epimetheus:8789
      SSL_CERT_FILE: /ca/epimetheus-ca.pem
      REQUESTS_CA_BUNDLE: /ca/epimetheus-ca.pem
      CURL_CA_BUNDLE: /ca/epimetheus-ca.pem
      NODE_EXTRA_CA_CERTS: /ca/epimetheus-ca.pem
      NODE_USE_ENV_PROXY: "1"
      PYTHONUNBUFFERED: "1"
`, image)
	for _, s := range services {
		if s == "github" {
			b.WriteString("      GITHUB_API_URL: https://api.github.com\n")
		}
		if s == "gemini" {
			b.WriteString("      GEMINI_API_URL: https://generativelanguage.googleapis.com\n")
		}
		for _, k := range initServices[s].secrets {
			fmt.Fprintf(&b, "      %s: ${%s:?}\n", k, k)
		}
	}
	fmt.Fprintf(&b, `    volumes:
      - ca:/ca:ro
      - %s
    networks: [agent_net]            # no route to the internet except through the proxy
    depends_on: [epimetheus]
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    tmpfs: ["/tmp"]

networks:
  agent_net:
    internal: true
  egress: {}

volumes:
  ca: {}
`, yq(code+":/app:ro"))
	return b.String()
}
