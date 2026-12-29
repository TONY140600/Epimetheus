# Try the MCP wrapper

Needs Node and a built binary (`make build`). No accounts or keys. The first run downloads
`@modelcontextprotocol/server-filesystem`.

From the repository root, first create an approver key and switch on the undo rule
(both ask for your passphrase):

```bash
bin/epimetheus approvals keygen       # once; copy the public key it prints
export EPIMETHEUS_APPROVER_PUBKEY=<public key>
bin/epimetheus rules enable fs_move_file --rules examples/mcp/rules.yaml --data-dir examples/mcp/data
node examples/mcp/try.mjs
```

The read passes. The move and the write wait for your approval: answer from a second terminal
with the commands the script prints. If you approve the move, it can then be undone.
Without the `rules enable` step no undo is stored.

## What the wrapper covers
- MCP servers started as a local process (**stdio**). Remote HTTP servers are not wrapped.
- Every `tools/call` is gated and recorded. Tools the server marks `readOnlyHint` pass: you trust the server on that.
- A write without a rule waits for approval and cannot be undone. No MCP undo rules are built in.
- Other MCP messages (resources, prompts) are forwarded without gating.
- It is a gate, not a sandbox: the server and your agent keep their own access to your machine.
