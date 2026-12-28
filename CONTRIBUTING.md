# Contributing

## Current policy: issues welcome, pull requests not accepted (for now)

Epimetheus is an early-stage project and, for now, **external code contributions (pull requests) are not accepted**. Pull requests are closed without review. This keeps authorship and licensing of the code simple while the project is young; it is not a judgement on the quality of your work.

What **is** welcome:

* **Bug reports.** Include `epimetheus version`, what you did, what you expected and what happened.
* **Rule evidence and requests.** For a new or changed built-in rule, open an issue with the request, the inverse that Epimetheus generated (the `epimetheus undo <run>` plan) and confirmation, against a real sandbox or test account, that the system returned to its previous state. Describe it in words; the maintainers will write the rule.
* **Ideas and questions.**
* **Security reports.** Do not open a public issue; see [SECURITY.md](SECURITY.md).

Please do not paste substantial code into issues. If you include a short snippet, you confirm that you have the right to share it and that it may be used in the project under the GNU Affero General Public License v3.0 only.

You are free to fork the project under the terms of the GNU Affero General Public License v3.0 only.

This policy may change. If the project starts accepting code contributions, this file will describe the terms.

## Development (maintainers and forks)

The project deliberately has **no third-party Go dependencies**; please keep it that way (the standard library is enough for almost everything here).

```bash
go vet ./...
go test -race -count=1 ./...
make build
```
Python 3 is needed only for the MCP end-to-end test (it is skipped when absent). Format with `gofmt`.

Layout: `internal/ledger` (ledger, vault, scrubber) · `internal/rules` (DSL, classifier, templates, built-ins) · `internal/proxy` (HTTP proxy, MCP wrapper, approvals, outbox) · `internal/saga` (rollback) · `internal/report` · `internal/ui` · `cmd/epimetheus` · `internal/e2e` (scenario tests with mock upstreams).

## Guidelines for rules

A new or changed built-in rule should come with:

1. **Evidence against a real sandbox/test account**: the request, the inverse that Epimetheus generated (`epimetheus undo <run>` plan), and confirmation that the system returned to its previous state.
2. A unit or e2e test with a mock upstream (see `internal/e2e` and `internal/rules/rules_test.go`).
3. The correct effect class. If an action cannot be safely undone, classify it `DESTRUCTIVE_WRITE` (held) rather than writing a lossy inverse. Say in `note:` why.
4. Edge cases considered: partial failures, already-deleted resources, rate limits, human edits in between (`drift_check`, `max_age_seconds`).

## Changes

Keep changes focused; include tests for behaviour changes; update `docs/` and the README when flags or semantics change; note user-visible changes in `CHANGELOG.md`.
