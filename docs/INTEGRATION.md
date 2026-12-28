# Integrating an agent

[← README](../README.md)

## With the real GitHub API

Use a throwaway repository and a fine-grained token limited to it (Issues, Pull requests, Contents: read/write). Only some GitHub operations have been checked against the live API (see [Status and limitations](STATUS.md)).

Your agent (`agent.py` below is a placeholder for your own program) must read the GitHub base URL from `GITHUB_API_URL`; calls sent straight to `api.github.com` are not gated.

```bash
bin/epimetheus approvals keygen          # once: asks for a passphrase (12+ characters), prints the public key
export EPIMETHEUS_APPROVER_PUBKEY=...    # paste the public key
export GITHUB_TOKEN=github_pat_...       # the sandbox token

bin/epimetheus run --mode guarded --run-name first \
  --upstream github=https://api.github.com -- python3 agent.py
```

When a destructive call is held, decide from a second terminal in the same directory:

```bash
bin/epimetheus approvals list
bin/epimetheus approvals approve <id>    # asks for your passphrase
bin/epimetheus approvals reject <id> --reason "not this one"
```

The agent's HTTP timeout must be longer than `--hold-timeout` (default 10 minutes). Afterwards, check that every GitHub call you expected is in the ledger:

```bash
bin/epimetheus runs inspect first --tree
bin/epimetheus rollback first            # dry run; add --apply to execute
```

## Environment set by `run`

`epimetheus run -- <command>` sets these environment variables for the child process:

| Variable | Value |
|---|---|
| `OPENAI_BASE_URL` | `http://127.0.0.1:<port>/openai/v1` |
| `ANTHROPIC_BASE_URL` | `http://127.0.0.1:<port>/anthropic` |
| `GITHUB_API_URL` | `http://127.0.0.1:<port>/github` |
| `EPIMETHEUS_PROXY_URL`, `EPIMETHEUS_RUN_ID`, `EPIMETHEUS_BRANCH_ID`, `EPIMETHEUS_SEED`, `EPIMETHEUS_CLOCK_URL` | run metadata |
| `EPIMETHEUS_HOLD_TIMEOUT` | how long a held call waits (the agent's HTTP timeout must exceed it) |

`EPIMETHEUS_VAULT_KEY` and `EPIMETHEUS_APPROVAL_KEY` are removed from the child's environment (also for `epimetheus mcp`).

### Base URLs

Only the three variables above are set automatically, and many SDKs ignore some or all of them. Add your own with `--env NAME=VALUE` (repeatable; `{proxy}` expands to the proxy URL), after adding the provider with `--upstream`:

```bash
epimetheus run --upstream supabase=https://<project>.supabase.co \
  --env 'SUPABASE_URL={proxy}/supabase' -- python agent.py
```

Variables that the agent's code does not read have no effect, so check, don't assume: if the agent makes no call through the proxy, `run` prints a WARNING when it ends; and `epimetheus runs inspect <run> --tree` must list every call you expect. Calls that are missing from the ledger were not gated. Whether an SDK honours the variables depends on the SDK; otherwise set the base URL in code. The URL scheme is always `http://<proxy>/<provider>/<original path>`:

```python
OpenAI(base_url="http://127.0.0.1:8787/openai/v1")
Anthropic(base_url="http://127.0.0.1:8787/anthropic")
Github(base_url="http://127.0.0.1:8787/github")            # PyGithub
```

Built-in providers: `openai anthropic github sendgrid twilio slack resend`. Add any other API with `--upstream name=https://host` (e.g. `--upstream supabase=https://<project>.supabase.co`).

**Credentials:** the agent keeps sending its own `Authorization` header. Epimetheus forwards it, stores it encrypted in the vault, and references it as `vault://…` in the ledger so that undo can run later.

**One proxy, many runs:** send `X-Epimetheus-Run: <name>` to attach a request to a named run (created on first use). Responses carry `X-Epimetheus-Run`, `X-Epimetheus-Seq`, `X-Epimetheus-Event`, `X-Epimetheus-Effect`; `X-Epimetheus-*` request headers are never forwarded upstream.

### MCP (stdio)

Wrap the server command in your MCP client configuration:

```json
{ "mcpServers": { "tickets": {
    "command": "epimetheus",
    "args": ["mcp", "--mode", "guarded", "--rules", "./rules", "--", "<your-mcp-server-command>", "<args>"] } } }
```

Every `tools/call` is classified (rule → `readOnlyHint` annotation → default hold), recorded, held for approval if needed, and can have an `mcp_inverse` compensation (another tool call, executed by starting the server again with the command recorded in the run). A held or rejected call returns a normal MCP result with `isError: true`.
