package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const macWarning = `Without Docker, Epimetheus only controls the requests that go through it.
The agent can get around it and read your files. Use this only with agents you trust.`

// chooseMode asks where the agent runs: "docker" or "mac" (directly on this computer).
func chooseMode(ask asker) (mode string, err error) {
	_, err = until(ask, "Where does the agent run? 1) Docker (recommended)  2) directly on this computer [1]: ", false, func(v string) error {
		switch v {
		case "", "1":
			mode = "docker"
		case "2":
			mode = "mac"
		default:
			return errors.New("answer 1 or 2")
		}
		return nil
	})
	if err != nil || mode == "docker" {
		return mode, err
	}
	fmt.Println("\n" + macWarning)
	a, err := ask("Type yes to continue: ", false)
	if err == nil && !strings.EqualFold(a, "yes") {
		err = errors.New("nothing was written")
	}
	return mode, err
}

// writeMode records the mode for the inspector.
func writeMode(dir, mode string) error {
	data := filepath.Join(dir, "epimetheus-data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(data, "mode"), []byte(mode+"\n"), 0o600)
}

func sh(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// writeMacSetup writes a script that starts the proxy. It stores no key: the agent keeps its own.
func writeMacSetup(dir, bin, pub string, ask asker) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	var upstreams []string
	if _, err := until(ask, "Services (github, gemini, anthropic, openai) and other hosts as name=host, comma separated [github]: ", false, func(v string) error {
		if v == "" {
			v = "github"
		}
		upstreams = nil
		for _, s := range strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return r == ',' || r == ' ' }) {
			if name, host, ok := strings.Cut(s, "="); ok && nameRe.MatchString(name) && hostRe.MatchString(host) {
				upstreams = append(upstreams, name+"=https://"+host)
			} else if svc, known := initServices[s]; known && svc.url != "" {
				upstreams = append(upstreams, s+"="+svc.url)
			} else {
				return fmt.Errorf("%q: use a name from the list or name=api.example.com", s)
			}
		}
		if len(upstreams) == 0 {
			return errors.New("a service is required")
		}
		return nil
	}); err != nil {
		return "", err
	}
	sort.Strings(upstreams)
	upstreams = slices.Compact(upstreams)
	if err := writeMode(dir, "mac"); err != nil {
		return "", err
	}
	script := "#!/bin/sh\n# Written by \"epimetheus init\". Add options after it, such as: --rules DIR\nexec " + sh(bin) +
		" proxy start --data-dir " + sh(filepath.Join(dir, "epimetheus-data")) + " --approver-pubkey " + sh(pub) + " --only-listed"
	for _, u := range upstreams {
		script += " --upstream " + sh(u)
	}
	for name, content := range map[string]string{"start.sh": script + " \"$@\"\n", ".gitignore": "*\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			return "", err
		}
	}
	fmt.Printf("\nReady. Start the proxy:\n  %s\n\nIn your agent, use http://127.0.0.1:8787/<service> as the base address.\nInspector (switches and proofs are kept in this data folder):\n  %s ui --data-dir %s\n",
		sh(filepath.Join(dir, "start.sh")), sh(bin), sh(filepath.Join(dir, "epimetheus-data")))
	return dir, nil
}
