# CLI reference

[← README](../README.md)

Common flag: `--data-dir DIR` (default `$EPIMETHEUS_DIR` or `./.epimetheus`). `<ref>` is a run id, run name, branch id or branch name.

| Command | Purpose |
|---|---|
| `epimetheus demo` | hold, approval and rollback against a built-in fake GitHub |
| `epimetheus rules list \| enable <id> \| disable <id>` | switch rules on and off (`--rules`, `--data-dir`, `--approver-key`); see RULES.md |
| `epimetheus proxy start` | run the proxy. Flags: `--host` (127.0.0.1) `--port` (8787) `--ui-port` (8788, 0 = off) `--mode` `--rules` `--upstream` `--unknown-write hold\|allow` `--irreversible hold\|delay` `--only-listed` `--hold-timeout` (10m) `--outbox-delay` (60s) `--scrub-pii` (true) `--notify-url` `--run-name` `--run` |
| `epimetheus run [flags] -- cmd…` | proxy on a free port + launch `cmd` with base URLs set; exits with `cmd`'s exit code |
| `epimetheus mcp [flags] -- server…` | MCP stdio wrapper (same flags; plus `--replay <branch> --from-seq N`) |
| `epimetheus report <ref> [--json] [--suggest-rules]` | coverage: undoable / gated / uncovered writes, per-endpoint table |
| `epimetheus undo <ref> [--last N \| --seq N] [--yes]` | undo the last N undoable actions (default 1); plan only without `--yes` |
| `epimetheus rollback <ref> [--apply] [--from-seq N] [--json]` | plan/execute LIFO compensation; exit code 3 on `PARTIAL_ROLLBACK` |
| `epimetheus approvals list [--all]` · `approve <id> [--grant D] [--set-body F]` · `reject <id> [--reason T]` | approval queue |
| `epimetheus compare <a> <b>` | two runs or branches side by side: calls, errors, stopped calls, tokens, latency; `--price-in` `--price-out` (per million tokens) add an estimated cost |
| `epimetheus outbox list` · `cancel <id>` | calls waiting to be sent (only with `--irreversible delay`) |
| `epimetheus runs list [--limit N]` · `runs inspect <ref> [--tree] [--json]` | inspect runs and event trees |
| `epimetheus fork <ref> --at-seq N --name NAME` | branch a run at an event |
| `epimetheus replay <ref> [--from-seq N] [--override-model M] [--override-system FILE] [--strict=false]` | replay proxy (see above) |
| `epimetheus verify <ref>` | verify the SHA-256 hash chain of a run |
| `epimetheus ui [--port N]` | standalone web inspector |

Environment: `EPIMETHEUS_DIR`, `EPIMETHEUS_VAULT_KEY` (vault passphrase), `EPIMETHEUS_NOTIFY_URL`.
Webhook payload (`--notify-url`): `{"text": "...", "approval": {…}}` — compatible with Slack incoming webhooks.

## rules verify

Tries the undo of one rule on a **test account**. It really writes to the service.

```bash
epimetheus rules verify github/issues_update_label --rules rules-drafts \
  --upstream github=https://api.github.com --token-env TEST_TOKEN \
  --create /repos/OWNER/REPO/labels --create-body '{"name":"epi-trial","color":"ff0000"}' \
  --action '/repos/OWNER/REPO/labels/{{created.name}}' --body '{"color":"00ff00"}'
```

The item may be changed at another address than the one that created it, as GitHub comments are: `--create /repos/O/R/issues/1/comments --action '/repos/O/R/issues/comments/{{created.id}}'`. The command first checks that the address returns the `id` it just created.

For a rule on a POST that creates something, give only `--action` and `--body`. The result is signed with the approver key and holds for that version of the rule only. `updated_at` may differ; add `--ignore FIELD` for other fields. A trial covers the values it used, not every possible case.

## keys

`keys add|list|remove`, `keys import --setup DIR` and `unlock --setup DIR`: see [KEYS.md](KEYS.md).

## notify

`epimetheus notify [--data-dir DIR]` watches a data folder and alerts for each new pending approval (on macOS a window with Terminal and Inspector buttons; `--rules DIR` for the inspector); needed when the proxy runs in Docker. `--test` shows one.

## Run status

`RECORDED`: the calls of this run are in the ledger and it was not rolled back. It does not mean a process is running. `ROLLED_BACK` and `PARTIAL_ROLLBACK` appear after a rollback of the whole run. The JSON API still returns `RUNNING` for `RECORDED`.
