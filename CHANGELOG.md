# Changelog

## Unreleased

- A service key that is rejected (401, or Google's 400 `API_KEY_INVALID`) is reported once in the log, as a notification, in the inspector and beside a failed undo.
- `keys add` on an existing service keeps its address.

## 1.0.0 - 2026-12-27

First public release.

- Proxy for AI agents: records their calls to HTTP APIs and MCP servers, holds risky ones for your approval and undoes the ones a rule knows how to undo.
- Approvals signed with a passphrase-protected key, from the terminal or the inspector, with a desktop alert.
- Undo rules you can switch on and off, draft with AI and try on a test account.
- Service keys stored encrypted; the agent gets a placeholder.
- Setup for Docker (recommended) or to run directly on your computer.

Not yet reviewed by a third party. See "What it cannot protect against" in the README.
