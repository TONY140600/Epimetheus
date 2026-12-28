# How it works

[← README](../README.md)

## Effect classes

Every outgoing call is classified **before** it is forwarded:

| Class | Typical calls | Guarded-mode behaviour |
|---|---|---|
| `READ_ONLY` | `GET`/`HEAD`/`OPTIONS`, LLM endpoints, MCP tools with `readOnlyHint` | forwarded; response stored |
| `REVERSIBLE_WRITE` | create issue, add label, insert row — *when a compensation rule exists* | forwarded; the inverse action is computed from the request/response and stored (`READY`) |
| `DESTRUCTIVE_WRITE` | `DELETE`, merging a PR, **any write with no matching rule** | held (`TOOL_CALL_HELD`) until approve / reject / modify |
| `IRREVERSIBLE` | email, SMS, Slack posts | held for approval, every time; with `--irreversible delay`, queued instead: the agent gets a synthetic `202` and the call is sent after `--outbox-delay` unless canceled |
| deny (`action: deny`) | whatever your policy forbids | `403 epimetheus_denied`, never forwarded |

A `REVERSIBLE_WRITE` is also held when its undo would be missing or partial: the rule stores no inverse, the previous state cannot be read or may be cut off, the inverse covers only the first of several items, or the request is an upsert. If you approve it, no inverse is stored and `rollback` lists it as not undoable. These checks cannot foresee an inverse that fails later, for example because the resource changed in the meantime.

Classification order: first matching rule (yours before built-ins) → `GET/HEAD/OPTIONS` ⇒ read-only → `DELETE` ⇒ destructive → any other write ⇒ governed by `--unknown-write` (`hold`, the default, or `allow`).
In `--mode live` the class is computed and recorded but **nothing is held, delayed or denied**.

## Modes

| Mode | Command | What it does |
|---|---|---|
| **live** (shadow) | `--mode live` | forwards everything; records and classifies; use it with `epimetheus report` |
| **guarded** | `--mode guarded` (default) | applies the approval gate and deny rules |
| **replay** | `epimetheus replay` | answers events up to a fork point from the ledger (no network, no side effects); goes live afterwards |
| **rollback** | `epimetheus undo` / `rollback` | executes stored inverse actions |

## Undo semantics

* The inverse is **pre-computed at execution time** from the request and response (e.g. `POST /issues` → `PATCH /issues/{{res.body.number}}` with `state=closed`) and stored with the event. At undo time Epimetheus only replays stored inverses, newest first.
* Inverses run with the credentials the agent used, taken from the encrypted vault, plus an `Idempotency-Key`, with retries and backoff.
* `preconditions.max_age_seconds` and `drift_check` (ETag) let Epimetheus **skip** an inverse instead of overwriting a later change → the run ends `PARTIAL_ROLLBACK` and the CLI exits with code 3.
* Actions with no inverse (approved deletes, dispatched emails) are listed as `UNCOMPENSABLE`. Undo is **bounded compensation, not a backup system**: an inverse can fail or be skipped, and a sent email stays sent.

## Fork and replay (secondary feature)

```bash
bin/epimetheus fork trial --at-seq 12 --name try-fix
bin/epimetheus replay try-fix --override-model claude-sonnet-4 --override-system prompt.txt
```
Events with `seq ≤ 12` are served from the ledger (strict request matching, `409 epimetheus_replay_divergence` if the agent deviates); later calls go live and are recorded on the new branch. This replays the agent's **external calls**; it does not make the agent's own code deterministic. `epimetheus run` exposes a recorded seed and clock (`EPIMETHEUS_SEED`, `GET /_epimetheus/clock`) that an agent *may* read.
