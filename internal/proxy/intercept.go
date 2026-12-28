package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// PROTOTYPE. Interceptor is a forward proxy (HTTPS_PROXY) that terminates TLS for
// the listed destinations only and hands each request to the Engine, so that
// clients need no per-SDK base URL. Everything else is refused.
type Interceptor struct {
	engine *Engine
	hosts  map[string]string           // hostname -> provider
	certs  map[string]*tls.Certificate // hostname -> leaf
	caPEM  []byte
	conns  chan net.Conn
	done   chan struct{}
	once   sync.Once
}

// NewInterceptor issues one certificate per listed upstream. The CA private key is
// a local variable: it is never stored and is unreachable once this returns.
func NewInterceptor(e *Engine, upstreams map[string]string) (*Interceptor, error) {
	i := &Interceptor{engine: e, hosts: map[string]string{}, certs: map[string]*tls.Certificate{},
		conns: make(chan net.Conn), done: make(chan struct{})}
	for name, base := range upstreams {
		u, err := url.Parse(base)
		if err != nil {
			return nil, fmt.Errorf("upstream %s: %w", name, err)
		}
		h := strings.ToLower(u.Hostname())
		if u.Scheme != "https" || h == "" || net.ParseIP(h) != nil || strings.Contains(h, "*") ||
			(u.Port() != "" && u.Port() != "443") || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.User != nil {
			return nil, fmt.Errorf("upstream %s=%s: interception needs a plain https://hostname (port 443, no path)", name, base)
		}
		if other, dup := i.hosts[h]; dup {
			return nil, fmt.Errorf("upstreams %s and %s use the same host %s", other, name, h)
		}
		i.hosts[h] = name
	}
	if len(i.hosts) == 0 {
		return nil, errors.New("interception needs at least one upstream")
	}

	names := make([]string, 0, len(i.hosts))
	for h := range i.hosts {
		names = append(names, h)
	}
	sort.Strings(names)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	_, all4, _ := net.ParseCIDR("0.0.0.0/0")
	_, all6, _ := net.ParseCIDR("::/0")
	ca := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "Epimetheus ephemeral CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(90 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign,
		// Name constraints: this CA is not valid for any other name or for IP addresses.
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: names,
		ExcludedIPRanges: []*net.IPNet{all4, all6},
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	parent, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	for _, h := range names {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		leaf := &x509.Certificate{
			SerialNumber: serial(), Subject: pkix.Name{CommonName: "Epimetheus"}, DNSNames: []string{h},
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, parent, &key.PublicKey, caKey)
		if err != nil {
			return nil, err
		}
		i.certs[h] = &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	}
	i.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return i, nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		panic(err)
	}
	return n
}

// CACert is the public certificate the agent must trust.
func (i *Interceptor) CACert() []byte { return i.caPEM }

// Serve accepts proxy connections on ln until ctx is done.
func (i *Interceptor) Serve(ctx context.Context, ln net.Listener) error {
	outer := &http.Server{Handler: http.HandlerFunc(i.connect), ReadHeaderTimeout: 30 * time.Second}
	inner := &http.Server{Handler: http.HandlerFunc(i.request), ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout: 2 * time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { _ = inner.Serve(&connListener{i: i, addr: ln.Addr()}) }()
	go func() {
		<-ctx.Done()
		i.once.Do(func() { close(i.done) })
		_ = inner.Close()
		_ = outer.Close()
	}()
	if err := outer.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (i *Interceptor) refuse(w http.ResponseWriter, code int, what, why string) {
	i.engine.cfg.Logf("BLOCK %s: %s, nothing was sent", what, why)
	writeJSON(w, code, map[string]any{"error": "epimetheus_blocked", "reason": why})
}

// connect handles the client's CONNECT host:443.
func (i *Interceptor) connect(w http.ResponseWriter, r *http.Request) {
	what := r.Method + " " + r.Host
	if r.Method != http.MethodConnect {
		i.refuse(w, 403, what, "only HTTPS through CONNECT is supported")
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	host = strings.ToLower(host)
	if err != nil || port != "443" || i.certs[host] == nil {
		i.refuse(w, 403, what, "not a listed destination")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		i.refuse(w, 500, what, "hijacking unavailable")
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	if brw.Reader.Buffered() > 0 { // data sent before the tunnel was accepted
		conn.Close()
		return
	}
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		conn.Close()
		return
	}
	tc := tls.Server(conn, &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if !strings.EqualFold(h.ServerName, host) {
				return nil, fmt.Errorf("SNI %q does not match CONNECT %q", h.ServerName, host)
			}
			return i.certs[host], nil
		}})
	select {
	case i.conns <- tc:
	case <-i.done:
		conn.Close()
	}
}

// request handles one decrypted request.
func (i *Interceptor) request(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil {
		i.refuse(w, 403, r.Method, "not a TLS request")
		return
	}
	host := strings.ToLower(r.TLS.ServerName)
	provider := i.hosts[host]
	what := r.Method + " " + host
	switch h := strings.ToLower(r.Host); {
	case provider == "" || (h != host && h != host+":443"):
		i.refuse(w, 421, what, "Host header does not match the tunnel")
	case !strings.HasPrefix(r.URL.Path, "/"):
		i.refuse(w, 400, what, "invalid path")
	default:
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + provider + r.URL.Path
		if r.URL.RawPath != "" {
			r2.URL.RawPath = "/" + provider + r.URL.RawPath
		}
		i.engine.ServeHTTP(w, r2)
	}
}

// connListener feeds hijacked tunnels to the inner http.Server.
type connListener struct {
	i    *Interceptor
	addr net.Addr
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.i.conns:
		return c, nil
	case <-l.i.done:
		return nil, net.ErrClosed
	}
}
func (l *connListener) Close() error   { return nil }
func (l *connListener) Addr() net.Addr { return l.addr }
