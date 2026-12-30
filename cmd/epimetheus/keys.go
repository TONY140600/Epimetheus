package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

// unlockKeys asks for the passphrase if the data directory holds keys.
func unlockKeys(st *ledger.Store) error {
	if !proxy.HasKeys(st.Dir()) {
		return nil
	}
	pass, err := readSecret("Passphrase for the stored service keys: ")
	if err != nil {
		return err
	}
	return proxy.Unlock(st, pass)
}

// cmdUnlock opens a waiting proxy. With --setup it asks here and passes it into the container.
func cmdUnlock(args []string) error {
	f := flag.NewFlagSet("unlock", flag.ContinueOnError)
	setup := f.String("setup", "", "folder written by `epimetheus init` for Docker")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *setup == "" { // inside the container: one line on standard input
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if err := proxy.SendUnlock(proxy.Socket(), strings.TrimRight(line, "\r\n")); err != nil {
			return err
		}
		fmt.Println("unlocked")
		return nil
	}
	pass, err := readHidden("Approver key passphrase: ")
	if err != nil {
		return err
	}
	c := exec.Command("docker", "compose", "exec", "-T", "epimetheus", "/epimetheus", "unlock")
	c.Dir, c.Stdin, c.Stdout, c.Stderr = *setup, strings.NewReader(pass+"\n"), os.Stdout, os.Stderr
	return c.Run()
}

// secretVars are the .env entries `keys import` moves into the encrypted file.
var secretVars = map[string]string{"GITHUB_TOKEN": "github", "GEMINI_API_KEY": "gemini", "ANTHROPIC_API_KEY": "anthropic", "OPENAI_API_KEY": "openai", "SUPABASE_KEY": "supabase"}

// importEnv replaces the real keys of a setup's .env with placeholders.
func importEnv(setup, pass string) ([]string, error) {
	path := filepath.Join(setup, ".env")
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	env := readEnvFile(path)
	var done []string
	for name, value := range env {
		service, ok := secretVars[name]
		if !ok || value == "" || strings.HasPrefix(value, "epi_") {
			continue
		}
		base := initServices[service].url
		if service == "supabase" {
			base = strings.TrimRight(env["SUPABASE_URL"], "/")
		}
		fake, err := proxy.AddKey(filepath.Join(setup, "epimetheus-data"), pass, service, base, value)
		if err != nil {
			return done, fmt.Errorf("%s: %w", name, err)
		}
		// Written at once, so a later failure cannot leave a stored key in the file.
		env[name] = fake
		var b strings.Builder
		names := make([]string, 0, len(env))
		for k := range env {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, k := range names {
			fmt.Fprintf(&b, "%s='%s'\n", k, env[k])
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			return done, err
		}
		done = append(done, name)
	}
	return done, nil
}

func cmdKeys(args []string) error {
	var c common
	f := newFS("keys", &c)
	base := f.String("url", "", "address of the service, if it is not a well-known one")
	setup := f.String("setup", "", "with import: the Docker setup folder")
	pos, _, err := parse(f, args)
	if err != nil {
		return err
	}
	usage := errors.New("usage: epimetheus keys add <service> [--url https://host] | list | protect | remove <service>  [--data-dir DIR]\n   or: epimetheus keys import --setup DIR")
	if len(pos) == 0 || pos[0] != "list" && pos[0] != "protect" && pos[0] != "import" && len(pos) != 2 || pos[0] == "import" && *setup == "" {
		return usage
	}
	// The approver passphrase is the only one to remember, and this catches typos.
	pass, err := readSecret("Approver key passphrase: ")
	if err != nil {
		return err
	}
	signer, err := proxy.LoadApproverKey(envOr("EPIMETHEUS_APPROVER_KEY", proxy.DefaultApproverKeyPath()), pass)
	if err != nil {
		return err
	}
	clear(signer)
	if pos[0] == "protect" {
		if err := proxy.ProtectVault(c.dataDir, pass); err != nil {
			return err
		}
		fmt.Println("vault.key is now inside the encrypted file: undo needs the passphrase from now on")
		return nil
	}
	if pos[0] == "import" {
		done, err := importEnv(*setup, pass)
		fmt.Printf("moved out of %s/.env: %s\nThen: cd %s && docker compose up --build -d\n      epimetheus unlock --setup %s\n", *setup, strings.Join(done, ", "), *setup, *setup)
		return err
	}
	keys, err := proxy.LoadKeys(c.dataDir, pass)
	if err != nil {
		return err
	}
	switch pos[0] {
	case "list":
		for name, k := range keys {
			if k.URL == "" {
				continue
			}
			fmt.Printf("%s  %s  give the agent: %s\n", name, k.URL, k.Fake)
		}
		return nil
	case "remove":
		delete(keys, pos[1])
		defer proxy.ForgetKey(c.dataDir, pos[1])
	case "add":
		name := pos[1]
		if *base == "" {
			*base = keys[name].URL // replacing a key keeps its address
		}
		if *base == "" {
			*base = proxy.DefaultUpstreams()[name]
			if svc, ok := initServices[name]; ok && *base == "" {
				*base = svc.url
			}
		}
		if !nameRe.MatchString(name) || !strings.HasPrefix(*base, "https://") {
			return errors.New("give the address of the service with --url https://…")
		}
		real, err := readHidden("Real key of " + name + " (not shown): ")
		if err != nil {
			return err
		}
		fake, err := proxy.AddKey(c.dataDir, pass, name, *base, real)
		if err != nil {
			return err
		}
		fmt.Println("give the agent this placeholder instead of the real key:\n  " + fake)
		return nil
	default:
		return usage
	}
	return proxy.SaveKeys(c.dataDir, pass, keys)
}
