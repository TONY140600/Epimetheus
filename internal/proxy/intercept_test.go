package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

type seen struct {
	mu    sync.Mutex
	calls []string
}

func (s *seen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.calls, "\n")
}

// setup runs an interceptor whose outbound connections all go to a fake upstream.
func setup(t *testing.T) (proxyURL, caFile string, ca []byte, up *seen) {
	up = &seen{}
	turn := 0
	fake := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.mu.Lock()
		defer up.mu.Unlock()
		up.calls = append(up.calls, r.Method+" "+r.Host+r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, ":generateContent") {
			turn++
			if turn == 1 {
				io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[
				 {"functionCall":{"name":"list_issues","args":{}}},
				 {"functionCall":{"name":"create_issue","args":{"title":"t","body":"b"}}},
				 {"functionCall":{"name":"delete_branch","args":{"name":"old"}}}]}}]}`)
			} else {
				io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"AGENT DONE"}]}}]}`)
			}
			return
		}
		if r.Method == "POST" {
			w.WriteHeader(201)
			io.WriteString(w, `{"number":7}`)
			return
		}
		io.WriteString(w, `[]`)
	}))
	t.Cleanup(fake.Close)

	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rs, err := rules.Load("")
	if err != nil {
		t.Fatal(err)
	}
	rs.UnknownWrite = "hold"
	ups := map[string]string{"github": "https://api.github.com", "gemini": "https://generativelanguage.googleapis.com"}
	eng, err := New(Config{Store: st, Rules: rs, Mode: "guarded", Upstreams: ups, HoldTimeout: 2 * time.Second, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	tr := fake.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.ServerName = "example.com" // name on httptest's certificate
	tr.DialContext = func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, fake.Listener.Addr().String())
	}
	eng.client.Transport = tr

	ic, err := NewInterceptor(eng, ups)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go ic.Serve(ctx, ln)
	caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, ic.CACert(), 0o644); err != nil {
		t.Fatal(err)
	}
	return "http://" + ln.Addr().String(), caFile, ic.CACert(), up
}

func client(proxyURL string, ca []byte) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	u, _ := url.Parse(proxyURL)
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{RootCAs: pool}}}
}

func TestInterceptAllowsListedAndRefusesTheRest(t *testing.T) {
	p, _, ca, up := setup(t)
	c := client(p, ca)
	res, err := c.Get("https://api.github.com/repos/o/r/issues")
	if err != nil || res.StatusCode != 200 || res.Header.Get("X-Epimetheus-Effect") != "READ_ONLY" {
		t.Fatalf("listed read: %v %+v", err, res)
	}
	res.Body.Close()
	before := up.String()

	for _, u := range []string{"https://evil.example/x", "https://api.openai.com/v1/models", "https://api.github.com:8443/x", "https://127.0.0.1/x", "http://api.github.com/x"} {
		res, err := c.Get(u)
		if err == nil {
			res.Body.Close()
			if res.StatusCode != 403 {
				t.Errorf("%s: got %d, want refusal", u, res.StatusCode)
			}
		}
	}
	req, _ := http.NewRequest("GET", "https://api.github.com/x", nil)
	req.Host = "evil.example"
	if res, err := c.Do(req); err != nil || res.StatusCode != 421 {
		t.Errorf("forged Host: %v %+v", err, res)
	} else {
		res.Body.Close()
	}
	if up.String() != before {
		t.Fatalf("a refused request reached the upstream:\n%s", up)
	}
}

// The unchanged example agent, configured only with HTTPS_PROXY and a CA file.
func TestInterceptRealExampleAgent(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	p, caFile, _, up := setup(t)
	cmd := exec.Command(py, "../../examples/gemini-agent/agent.py", "tidy the repo")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HTTPS_PROXY=" + p, "https_proxy=" + p, "SSL_CERT_FILE=" + caFile,
		"GITHUB_API_URL=https://api.github.com", "GEMINI_API_URL=https://generativelanguage.googleapis.com",
		"GITHUB_TOKEN=fake", "GEMINI_API_KEY=fake", "REPO=o/r"}
	out, err := cmd.CombinedOutput()
	t.Logf("%s\nupstream:\n%s", out, up)
	if err != nil || !strings.Contains(string(out), "AGENT DONE") {
		t.Fatalf("agent failed: %v", err)
	}
	if !strings.Contains(up.String(), "POST api.github.com/repos/o/r/issues") {
		t.Error("the write did not reach the upstream")
	}
	if strings.Contains(up.String(), "DELETE") {
		t.Error("the held delete reached the upstream")
	}
}

func TestInterceptRejectsUnsafeUpstreams(t *testing.T) {
	for _, u := range []string{"http://a.example", "https://10.0.0.1", "https://a.example:8443", "https://a.example/base", "https://*.example"} {
		if _, err := NewInterceptor(nil, map[string]string{"x": u}); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

// The Node example, configured only through the environment.
func TestInterceptNodeAgent(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	p, caFile, _, up := setup(t)
	cmd := exec.Command(node, "../../examples/intercept/agent.mjs", "list")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HTTPS_PROXY=" + p, "NODE_USE_ENV_PROXY=1", "NODE_EXTRA_CA_CERTS=" + caFile,
		"GITHUB_TOKEN=fake", "REPO=o/r"}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "-> 200") || !strings.Contains(up.String(), "GET api.github.com/repos/o/r/issues") {
		t.Fatalf("node agent: %v\n%s\nupstream: %s", err, out, up)
	}
}
