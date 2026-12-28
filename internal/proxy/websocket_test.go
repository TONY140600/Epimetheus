package proxy

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

func TestWebSocket(t *testing.T) {
	opened := make(chan struct{}, 10)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opened <- struct{}{}
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
		line, _ := rw.ReadString('\n')
		rw.WriteString("echo:" + line)
		rw.Flush()
	}))
	defer up.Close()

	try := func(allow bool, mode string) (string, *ledger.Store) {
		st, err := ledger.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		rs, err := rules.Load("")
		if err != nil {
			t.Fatal(err)
		}
		eng, err := New(Config{Store: st, Rules: rs, Mode: mode, HoldTimeout: 200 * time.Millisecond,
			Upstreams: map[string]string{"x": up.URL}, AllowWebSocket: map[string]bool{"x": allow}})
		if err != nil {
			t.Fatal(err)
		}
		px := httptest.NewServer(eng)
		t.Cleanup(px.Close)
		c, err := net.Dial("tcp", px.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(c, "GET /x/ws HTTP/1.1\r\nHost: p\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		br := bufio.NewReader(c)
		res, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != 101 {
			return res.Status, st
		}
		io.WriteString(c, "ciao\n")
		line, _ := br.ReadString('\n')
		return strings.TrimSpace(line), st
	}
	if got, _ := try(false, "live"); !strings.HasPrefix(got, "501") {
		t.Errorf("not enabled: %s", got)
	}
	if got, _ := try(true, "guarded"); !strings.HasPrefix(got, "504") {
		t.Errorf("guarded without approval: %s", got)
	}
	if len(opened) != 0 {
		t.Fatal("a blocked websocket reached the upstream")
	}
	if got, _ := try(true, "live"); got != "echo:ciao" {
		t.Errorf("live: %s", got)
	}
}
