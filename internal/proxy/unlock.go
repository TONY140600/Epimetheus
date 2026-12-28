package proxy

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// waiting is true while the proxy refuses every call because nobody has unlocked it yet.
var waiting atomic.Bool

// Socket is where a waiting proxy takes its passphrase: reachable only from inside its container.
func Socket() string { return filepath.Join(os.TempDir(), "epimetheus-unlock.sock") }

// WaitUnlock keeps the proxy closed until the passphrase arrives on the socket.
func WaitUnlock(st *ledger.Store, path string) error {
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	waiting.Store(true)
	go func() {
		defer ln.Close()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			pass, _ := bufio.NewReader(io.LimitReader(c, 4096)).ReadString('\n')
			err = Unlock(st, strings.TrimRight(pass, "\r\n"))
			if err != nil {
				time.Sleep(2 * time.Second)
				fmt.Fprintln(c, err)
				c.Close()
				continue
			}
			waiting.Store(false)
			fmt.Fprintln(c, "unlocked")
			c.Close()
			return
		}
	}()
	return nil
}

// SendUnlock hands the passphrase to a waiting proxy.
func SendUnlock(path, passphrase string) error {
	c, err := net.Dial("unix", path)
	if err != nil {
		return errors.New("no proxy is waiting to be unlocked")
	}
	defer c.Close()
	fmt.Fprintln(c, passphrase)
	answer, _ := bufio.NewReader(c).ReadString('\n')
	if a := strings.TrimSpace(answer); a != "unlocked" {
		return errors.New(a)
	}
	return nil
}
