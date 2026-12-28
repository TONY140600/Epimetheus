# Try the MCP wrapper

Needs Node and a built binary (`make build`). No accounts or keys. The first run downloads
`@modelcontextprotocol/server-filesystem`.

```bash
node examples/mcp/try.mjs
```

Read passes, move passes and can be undone, write waits for your decision.

## What the wrapper covers
- MCP servers started as a local process (**stdio**). Remote HTTP servers are not wrapped.
- Every `tools/call` is gated and recorded. Tools the server marks `readOnlyHint` pass: you trust the server on that.
- A write without a rule waits for approval and cannot be undone. No MCP undo rules are built in.
- Other MCP messages (resources, prompts) are forwarded without gating.
- It is a gate, not a sandbox: the server and your agent keep their own access to your machine.
