package main

import (
	"context"
	"fmt"
	"net"
	"os"

	"github.com/tony140600/epimetheus/internal/proxy"
)

// startInterceptor runs the PROTOTYPE forward proxy next to the reverse proxy.
func startInterceptor(ctx context.Context, p *proxyFlags, eng *proxy.Engine, port int, caOut string, stop func()) error {
	ups, err := parseUpstreams(p.upstreams, true)
	if err != nil {
		return err
	}
	// Drop the certificate of a previous start: its key no longer exists.
	if err := os.Remove(caOut); err != nil && !os.IsNotExist(err) {
		return err
	}
	ic, err := proxy.NewInterceptor(eng, ups)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", p.host, port))
	if err != nil {
		return err
	}
	tmp := caOut + ".tmp"
	if err := os.WriteFile(tmp, ic.CACert(), 0o644); err != nil {
		ln.Close()
		return err
	}
	if err := os.Rename(tmp, caOut); err != nil {
		ln.Close()
		return err
	}
	logf("interception (prototype) on %s: HTTPS_PROXY clients must trust %s; only listed hosts are reachable", ln.Addr(), caOut)
	go func() {
		if err := ic.Serve(ctx, ln); err != nil {
			logf("interception stopped: %v", err)
			stop()
		}
	}()
	return nil
}
