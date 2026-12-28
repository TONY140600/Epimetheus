package proxy

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/rules"
)

// Spellings a server may accept must not slip past the gate. "cat" echoes back
// whatever reaches the MCP server.
func TestMCPNoBypass(t *testing.T) {
	st, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs, err := rules.Load("")
	if err != nil {
		t.Fatal(err)
	}
	rs.UnknownWrite = "hold"
	eng, err := New(Config{Store: st, Rules: rs, Mode: "guarded", HoldTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	for name, line := range map[string]string{
		"batch":         `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rm"}}]`,
		"case variant":  `{"jsonrpc":"2.0","id":1,"method":"tools/call","Method":"ping","params":{"name":"rm"}}`,
		"notification":  `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"rm"}}`,
		"plain call":    `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rm"}}`,
		"repeated keys": `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"ping","params":{"name":"rm"}}`,
	} {
		var out bytes.Buffer
		if err := eng.MCPWrap(context.Background(), []string{"cat"}, strings.NewReader(line+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		// The only message allowed to reach the server is an unambiguous non-call.
		if got := out.String(); strings.Contains(got, `"tools/call"`) {
			t.Errorf("%s: a tools/call reached the server: %s", name, got)
		}
	}
}
