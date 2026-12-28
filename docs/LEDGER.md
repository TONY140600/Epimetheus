# Ledger format

[← README](../README.md)

Data directory layout:

```
.epimetheus/
  ledger.jsonl   append-only; one JSON record per line; per-run SHA-256 hash chain
  blobs/ab/<sha256>   content-addressed request/response bodies (scrubbed)
  vault.enc      AES-256-GCM encrypted credentials   (key: $EPIMETHEUS_VAULT_KEY or vault.key, 0600)
```

An event (abbreviated from real output; the upstream URL is shown as the real GitHub API):

```json
{
  "event_id": "evt_01MA9DT2VS4H23WKKF4JHH587Y",
  "run_id": "run_01MA9DT2V54VFGGMM8WG86KJ9Q",
  "branch_id": "br_01MA9DT2V50NF8EJMPMCFSMZZF",
  "seq": 1,
  "timestamp_virtual": "2026-12-20T09:51:29.657Z",
  "kind": "TOOL_CALL_COMMITTED",
  "effect_class": "REVERSIBLE_WRITE",
  "request_hash": "sha256:e8a711a5…",
  "response_hash": "sha256:55c0e150…",
  "request_blob": "27503c8b…", "response_blob": "3d6a916e…",
  "compensation": {
    "comp_id": "comp_01MA9DT2VTVTS6D0SKY85MRDEM", "rule_id": "github_create_issue",
    "strategy": "http_inverse", "method": "PATCH",
    "url": "https://api.github.com/repos/acme/web/issues/1",
    "body": "{\"state\":\"closed\",\"state_reason\":\"not_planned\"}",
    "headers_ref": "vault://github_06791ffb11", "status": "READY", "max_attempts": 3, "backoff_ms": 500
  },
  "metadata": { "provider": "github", "method": "POST", "path": "/repos/acme/web/issues",
                "latency_ms": 1, "status_code": 200, "model": null, "tokens_in": 0, "tokens_out": 0,
                "reason": "rule:github_create_issue" }
}
```

Event kinds: `TOOL_CALL_HELD`, `TOOL_CALL_COMMITTED`, `TOOL_CALL_REJECTED`, `TOOL_CALL_TIMEOUT`, `TOOL_CALL_FAILED`, `OUTBOX_QUEUED`, `OUTBOX_DISPATCHED`, `OUTBOX_CANCELED`, `COMPENSATION_EXECUTED`, `COMPENSATION_FAILED`, `COMPENSATION_SKIPPED`.
An event can appear more than once in the file (e.g. `HELD` then its final state); the latest version wins and every version stays in the hash chain. Several processes can use one data directory (the proxy and CLI commands coordinate with a file lock on Linux/macOS).
