# Compensation rule reference

Rules tell Epimetheus (1) how to **classify** a call and (2) how to **undo** it. They are plain YAML (or JSON, for `.json` files) kept in your repository and loaded with `--rules <dir-or-file>`. User rules are matched **before** the built-ins; the first match wins.

## Switching rules on and off

In guarded mode, every rule that lets a write through has a switch. Rules that only restrict (deny, destructive, irreversible) are always on.

| State | What happens to a matching write |
|---|---|
| off | waits for approval (even with `--unknown-write allow`) |
| on, not verified | waits for approval; once approved, the undo is stored |
| on | the rule applies as written |

- Built-in rules are on until you switch them off. **Your own rules are off until you switch them on**, and stay "not verified" (verification is not implemented yet).
- `epimetheus rules list | enable <provider/id> | disable <id>`, with the same `--rules` and `--data-dir` as the proxy. Switching off needs nothing; switching on asks for the approver key passphrase, and the proxy must be started with `--approver-pubkey`.
- In the browser: `epimetheus ui` (same `--data-dir` and `--rules`), page **Rules**. Switching on asks for the passphrase there; wrong passphrases are slowed down. The inspector built into the proxy can only switch off.
- A running proxy picks up the change. If a rule's content changes, it is off again.
- The state is in `rules-state.json` in the data directory. A missing or wrong signature means off. While the proxy runs, an older or deleted file does not switch anything back on. Limit: an older signed file put back while the proxy is **stopped** is accepted.

## File layout

```yaml
version: "0.1"
provider: "github"        # default provider for the rules below (can be overridden per rule)
rules:
  - id: "github_create_issue"
    ...
```

## Rule fields

| Field | Required | Meaning |
|---|---|---|
| `id` | yes | unique, stable identifier (shows up in the ledger as `rule:<id>`) |
| `provider` | no | provider alias the rule applies to (`github`, `slack`, or one you add with `--upstream`). Defaults to the file-level `provider`; empty = any |
| `match.method` | no | HTTP method; empty or `*` = any |
| `match.path_pattern` | yes for HTTP | path after the provider prefix. `:name` captures a segment into `req.params.name`; `*` matches one segment; `**` matches the rest |
| `match.tool` | yes for MCP | MCP tool name (`*` = any tool). A rule with `tool` applies to MCP calls only |
| `effect_class` | yes (except with `action: deny`) | `READ_ONLY`, `REVERSIBLE_WRITE`, `DESTRUCTIVE_WRITE` or `IRREVERSIBLE` |
| `action` | no | `deny` blocks the call outright in guarded mode (`403 epimetheus_denied`) |
| `require_approval` | no | `true` holds the call in guarded mode even when an inverse is stored, for inverses that may fail |
| `kind` | no | `llm` marks an LLM endpoint: model and token usage are recorded, and `replay --override-model/--override-system` apply |
| `compensate` | for undo | the inverse action (below). Only meaningful for `REVERSIBLE_WRITE` |
| `before_image` | no | URL template of a `GET` executed **before** the write; its JSON result is available as `before.body` |
| `drift_check.url_template` | no | URL of a `GET` whose `ETag` must still equal the one recorded at write time, else the inverse is skipped (`SKIPPED_DRIFT`) |
| `preconditions.max_age_seconds` | no | skip the inverse when the original event is older than this (`SKIPPED_EXPIRED`) |
| `retry_policy` | no | `max_attempts` (default 3), `backoff_ms` (default 500, linear) for the inverse call. 4xx other than 408/429 are not retried |
| `inject_headers` | no | headers added to the upstream request (e.g. `Prefer: return=representation` so the response carries the created row) |
| `note` | no | free text |

### `compensate`

| Field | Used by | Meaning |
|---|---|---|
| `strategy` | all | `http_inverse` (default), `mcp_inverse`, or `none` (reversible but nothing to undo) |
| `method` | `http_inverse` | HTTP method of the inverse call |
| `url_template` | `http_inverse` | path (starting with `/`, resolved against the provider's base URL) or absolute URL |
| `body_template` | `http_inverse` | request body of the inverse call (sent as `application/json`) |
| `tool`, `args_template` | `mcp_inverse` | MCP tool to call and its JSON arguments |

Values placed in `body_template` and `args_template` are escaped: inside quotes they stay text, outside quotes they become one JSON value. A JSON template that does not yield valid JSON leaves the action marked as not undoable.

## Templates

`{{ path.to.value }}` with dot and `[index]` access. Strings are inserted as-is, numbers as-is, objects/arrays as JSON (so `"{{before.body}}"`-style inlining of a whole document works when the template *is* the JSON). If a value cannot be resolved the compensation is recorded as `UNRESOLVED`; the call counts as **uncovered** in `epimetheus report` and appears as `UNCOMPENSABLE` in a rollback plan.

| Root | Contents |
|---|---|
| `req.method`, `req.path`, `req.rawquery` | the original request line |
| `req.params.*` | captures from `path_pattern` |
| `req.query.*` | query parameters |
| `req.headers.*` | non-secret request headers (lower-case names) |
| `req.body` | parsed JSON body, or form fields for `application/x-www-form-urlencoded`. **MCP:** the tool `arguments` |
| `res.status`, `res.headers.*`, `res.body` | the upstream response (headers lower-case; body parsed as JSON/form/text). **MCP:** the tool result; `res.body.json` is the parsed JSON found in `content[0].text`, if any |
| `before.body` | result of `before_image` (only when it succeeded) |

An inverse is only computed for responses with a `2xx` status. Transport errors and `5xx` on a write are recorded without a compensation (the write may or may not have been applied: check the target system before retrying).

Inverse calls are sent with an `Idempotency-Key` header (`idem_comp_<id>`), so a retried inverse is not applied twice by APIs that honour it.

## Examples

**Reversible HTTP write**
```yaml
- id: "linear_create_issue"
  provider: "linear"
  match: { method: "POST", path_pattern: "/issues" }
  effect_class: "REVERSIBLE_WRITE"
  compensate: { method: "DELETE", url_template: "/issues/{{res.body.id}}" }
  drift_check: { url_template: "/issues/{{res.body.id}}" }
```

**Restore a deleted row with a before-image**
```yaml
- id: "postgrest_delete"
  require_approval: true
  provider: "supabase"
  match: { method: "DELETE", path_pattern: "/rest/v1/:table" }
  effect_class: "REVERSIBLE_WRITE"
  before_image: "/rest/v1/{{req.params.table}}?{{req.rawquery}}"
  compensate:
    method: "POST"
    url_template: "/rest/v1/{{req.params.table}}"
    body_template: "{{before.body}}"
```

**MCP tool with an inverse tool**
```yaml
- id: "create_ticket"
  match: { tool: "create_ticket" }
  effect_class: "REVERSIBLE_WRITE"
  compensate:
    strategy: "mcp_inverse"
    tool: "delete_ticket"
    args_template: '{"id":{{res.body.json.id}}}'
```

**Always ask a human / never allow**
```yaml
- id: "github_merge_pr"
  provider: "github"
  match: { method: "PUT", path_pattern: "/repos/:owner/:repo/pulls/:n/merge" }
  effect_class: "DESTRUCTIVE_WRITE"
- id: "no_prod_deploys"
  provider: "github"
  action: "deny"
  match: { method: "POST", path_pattern: "/repos/:owner/:repo/deployments" }
```

## YAML subset

Epimetheus ships its own small parser (no dependencies). Supported: block maps and lists, single-line flow maps/lists (`{ a: 1 }`, `[a, b]`), quoted and plain scalars, `|` and `>` block scalars, `#` comments. Not supported: anchors/aliases, multi-document files, multi-line flow collections, tabs for indentation. Use `.json` if you need anything else.

## Workflow for writing rules

1. Run the agent in shadow mode: `epimetheus run --mode live -- …`
2. `epimetheus report <run> --suggest-rules > rules/new.yaml` and fill in the `compensate` blocks.
3. Re-run against a **sandbox** account, then `epimetheus undo <run> --yes` and check the system really returned to its previous state.
4. Rename the file, keep it in version control with your sandbox evidence, and re-test it after any API change. To suggest a rule for the built-in set, open an issue with that evidence (see CONTRIBUTING.md).

Compensation is best-effort: an inverse can fail, be skipped or be wrong if the rule is. The built-in rules are written from public API documentation and have not been verified against live APIs.

## Built-in rule sets

Built-in rule sets (`internal/rules/builtin/`) — **written from public API docs and tested against mock servers only; verify them against your own sandbox accounts before relying on them**:

| Provider | Reversible (inverse stored) | Held | Irreversible (asked every time) |
|---|---|---|---|
| `github` | create issue / PR / comment / ref, add label | delete ref, merge PR, `/graphql` | — |
| `supabase` (PostgREST) | insert; update/delete via before-image | — | — |
| `openai`, `anthropic` | — (LLM calls are read-only, tokens recorded) | — | — |
| `sendgrid`, `twilio`, `slack`, `resend` | — | — | mail / SMS / message send |

## Minimal example

Rules are YAML (or JSON) files in your repository, loaded with `--rules <dir>`; yours take precedence over the built-ins. Minimal example:

```yaml
version: "0.1"
provider: "github"
rules:
  - id: "github_add_label"
    match: { method: "POST", path_pattern: "/repos/:owner/:repo/issues/:issue_number/labels" }
    effect_class: "REVERSIBLE_WRITE"
    compensate:
      strategy: "http_inverse"
      method: "DELETE"
      url_template: "/repos/{{req.params.owner}}/{{req.params.repo}}/issues/{{req.params.issue_number}}/labels/{{req.body.labels[0]}}"
    retry_policy: { max_attempts: 3, backoff_ms: 500 }
    preconditions: { max_age_seconds: 86400 }
```

More examples: [`rules/example.yaml`](../rules/example.yaml).

## Drafting rules with Gemini

```bash
export GEMINI_API_KEY=...
epimetheus rules draft --name github --openapi <spec.json or URL> --path '/repos/{owner}/{repo}/labels'
epimetheus rules draft --name files --mcp -- <mcp server command>
```

Only the description of the service is sent (operations, field names, tool schemas), never keys or ledger data. `--dry-run` lists what would be drafted without sending anything. Drafts go to `rules-drafts/`, are **off**, and stay unverified.

The model's answer is checked in code. An inverse must be a documented call of the same service (under your `--path`), in the same scope as the original, on the same kind of resource; MCP inverses must be a related tool fed only with values of the call. These checks do not prove that a draft really undoes the call: read it, and it will keep asking for approval until verified.
