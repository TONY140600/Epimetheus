# Walkthrough with the demo agent

[← README](../README.md)

Run these from the repository folder after `make build` (needs Python 3).

## 1. Shadow mode — see what Epimetheus *would* have done, blocking nothing

The repository includes a demo agent and a GitHub-like mock server, so you can try this without any real account:

```bash
python3 examples/mock_upstream.py &            # mock API on 127.0.0.1:9911
bin/epimetheus run --mode live --run-name trial \
  --upstream github=http://127.0.0.1:9911 -- python3 examples/demo_agent.py
bin/epimetheus report trial
```

Output (run id shortened):

```
Coverage report — trial (run_01…)

  calls            13  (reads 1, LLM 0, tokens 0 in / 0 out)
  writes           12
  undoable         11  (92% of writes: inverse action recorded)
  gated            1  (destructive: approval required — held, or would be in guarded mode)
  irreversible     0  (cannot be undone: held for approval)
  UNCOVERED        0  (0% of writes: no compensation rule — held by default)

COVERED  COUNT  UNDOABLE  CLASS              CALL
yes      10     10        REVERSIBLE_WRITE   POST github/repos/acme/web/issues
yes      1      1         REVERSIBLE_WRITE   POST github/repos/acme/web/issues/:id/labels
yes      1      0         DESTRUCTIVE_WRITE  DELETE github/repos/acme/web/git/refs/heads/main
```

For your own agent, replace the command after `--` (for example `python3 agent.py`) and point `--upstream` at the APIs it calls. `bin/epimetheus report trial --suggest-rules > rules/suggested.yaml` writes a YAML skeleton for every uncovered endpoint.

`epimetheus run` starts the proxy on a free port, launches your command with provider base URLs pointed at it (see [Integrating an agent](INTEGRATION.md)), and writes the run to `./.epimetheus`.

## 2. Guarded mode — enforce

```bash
bin/epimetheus run --mode guarded --rules ./rules --notify-url "$SLACK_WEBHOOK_URL" -- python3 agent.py
```

When the agent attempts a destructive call, its HTTP request **blocks** and an approval is created:

```bash
bin/epimetheus approvals list
bin/epimetheus approvals approve <id>                 # or: --grant 10m  (auto-approve identical requests of this run for 10 min)
bin/epimetheus approvals reject  <id> --reason "unsafe target"
bin/epimetheus approvals approve <id> --set-body fixed.json   # approve with a modified request body
```

A rejected call returns `403 {"error":"epimetheus_rejected",...}` to the agent; a call with no decision before `--hold-timeout` returns `504` and is **not** executed.

## 3. Undo

```bash
bin/epimetheus undo trial                 # plan: the last undoable action
bin/epimetheus undo trial --yes           # execute it   (--last N, --seq N)
bin/epimetheus rollback trial             # plan for the whole run (dry-run is the default)
bin/epimetheus rollback trial --apply     # execute in LIFO order
bin/epimetheus runs inspect trial --tree
bin/epimetheus verify trial               # check the ledger hash chain
```

Web inspector (timeline, approvals, rollback plan): run `bin/epimetheus ui` in the same directory and open the exact URL it prints. `run` does not start it unless you pass `--ui-port 8788`. With an approver key, that inspector rejects with one click and approves after asking for your passphrase. It also lists the outbox, with a Cancel button for queued calls.
