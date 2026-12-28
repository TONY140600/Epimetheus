# Scope, privacy and data handling

[← README](../README.md)

## Scope and intended use

Epimetheus is a general-purpose building block that runs on your own machine or infrastructure. It is not a hosted service: nobody operates it on your behalf, and the maintainers do not see your traffic or your data.

* **You decide what it is connected to.** Epimetheus forwards to whatever upstream APIs and MCP servers you configure (`--upstream`, `epimetheus mcp`), with the credentials your agent already uses. Which systems an agent can reach, and which rules apply, is your configuration and your responsibility.
* **Built-in rules cover only the providers listed above** and only some GitHub operations have been checked by hand against the live API (see [Status and limitations](STATUS.md)). For anything else, writes are held by default (`--unknown-write hold`); with `--unknown-write allow` or `--mode live` they are forwarded.
* **Not designed, tested or supported for** financial or payment operations, medical or other safety-critical systems, or any setting where a wrong, late or missing gate or undo could cause serious harm or legal consequences. Epimetheus ships no rules for such systems. Do not rely on it for them.
* **Try it on a sandbox first**: staging systems and disposable credentials, in `--mode live` and then `--mode guarded`, before using it anywhere that matters.

## Privacy and data handling

* **Local only, no telemetry.** Epimetheus does not send telemetry, analytics, crash reports or update checks, and the web inspector loads no external resources. The only outgoing connections are the ones you cause: requests forwarded to the upstreams you configured, stored inverse actions executed by `undo`/`rollback`, `drift_check` requests, and the webhook if you set `--notify-url`. The maintainers receive no data.
  * *How this was checked (v1.0.0):* a review of every network call in the Go source (the only HTTP clients are the upstream forwarder, `undo`/`rollback`/`drift_check` and `--notify-url`; the inspector HTML has no external URLs), plus one end-to-end run with the network disabled except loopback (proxy, a mock upstream and a test client; requests were forwarded and recorded normally). This is not a formal third-party audit: no packet capture or syscall tracing was done, only that one scenario was exercised, and `proxy` inherits `HTTP_PROXY`/`HTTPS_PROXY` from the environment, so if you set those, upstream traffic goes through that proxy. Commands you launch with `run`/`mcp` are your own programs and can make any connection they like. If this matters to you, verify it in your environment (firewall, network namespace or container without egress) and report discrepancies as described in [SECURITY.md](../SECURITY.md).
* **What is stored on your disk** (`--data-dir`, default `./.epimetheus`): the ledger (`ledger.jsonl`), request/response bodies (`blobs/`, scrubbed), the encrypted vault (`vault.enc`) holding credentials and outbox payloads, and the vault key (`vault.key`) unless you provide `EPIMETHEUS_VAULT_KEY`.
* **It can still contain sensitive data.** Scrubbing is heuristic: it can miss personal data or secrets, so treat the data directory as sensitive. There is no automatic retention or deletion; access permissions, backups, retention and deletion are up to you.
* **You are responsible for the data you route through it.** You decide which systems and which personal data flow through Epimetheus and why, so compliance with the data-protection and other laws that apply to that data is yours (or your organisation's).
* **`--notify-url`** sends the approval's method, target URL and a preview of the request to the service you choose (for example Slack). Send it only to services you trust with that information.
* **Upstream providers** (including LLM APIs) receive what your agent sends, exactly as they would without Epimetheus.
* **Containers / non-loopback bind:** the Docker image listens on `0.0.0.0` inside the container and the proxy has **no authentication**: anyone who can reach the port can send requests through it with the credentials and upstreams you configured. Publish it as `-p 127.0.0.1:8787:8787` (as in the example above) or only on networks you trust. Epimetheus prints a warning at startup whenever `--host` is not a loopback address.
