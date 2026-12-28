package notify

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// script is what the Terminal window runs. Only the operator's own paths go in.
func script(bin, data string) string {
	b, d := quote(bin), " --data-dir "+quote(data)
	return "#!/bin/sh\nrm -f -- \"$0\"\n" + b + " approvals list" + d + "\necho\necho " +
		quote("To approve: "+b+" approvals approve ID"+d) + "\necho " +
		quote("To reject:  "+b+" approvals reject ID"+d) + "\nexec \"${SHELL:-/bin/sh}\"\n"
}

// inspectorArgs starts the inspector in the background: only the browser shows up.
func inspectorArgs(data, rules string) []string {
	args := []string{"ui", "--port", "0", "--open", "--data-dir", data}
	if rules != "" {
		args = append(args, "--rules", rules)
	}
	return args
}

// openTerminal runs a script in a new Terminal window, which needs no special permission.
func openTerminal(content string) error {
	f, err := os.CreateTemp("", "epimetheus-*.command")
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), 0o700); err != nil {
		return err
	}
	return exec.Command("open", f.Name()).Run()
}

// Alerter returns how to announce a waiting action. On macOS it is a window with buttons,
// because a system notification sent this way cannot open anything when clicked.
func Alerter(data, rules string) func(string) error {
	if runtime.GOOS != "darwin" {
		return Desktop
	}
	var open sync.Mutex     // one window at a time
	var inspector *exec.Cmd // the one started by the button, replaced on the next press
	abs := func(p string) string {
		if a, err := filepath.Abs(p); p != "" && err == nil {
			return a
		}
		return p
	}
	data, rules = abs(data), abs(rules)
	return func(text string) error {
		bin, err := os.Executable()
		if err != nil || !open.TryLock() {
			return err
		}
		go func() { // do not hold up the watcher while the window waits
			defer open.Unlock()
			out, err := exec.Command("osascript", "-e", "beep", "-e", "activate", "-e", fmt.Sprintf(
				"button returned of (display dialog %q with title \"Epimetheus\" buttons {\"Later\", \"Inspector\", \"Terminal\"} default button \"Terminal\" giving up after 300)", text)).Output()
			button := strings.TrimSpace(string(out))
			switch {
			case err != nil:
			case button == "Terminal":
				err = openTerminal(script(bin, data))
			case button == "Inspector":
				if inspector != nil {
					_ = inspector.Process.Kill()
					_ = inspector.Wait()
				}
				// Its own process, apart from the proxy. No output: the address holds a token.
				c := exec.Command(bin, inspectorArgs(data, rules)...)
				if err = c.Start(); err == nil {
					inspector = c
				}
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "epimetheus: alert:", err)
			}
		}()
		return nil
	}
}
