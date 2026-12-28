# Security model

[← README](../README.md)

**What Epimetheus is:** a policy, logging and best-effort recovery layer on the path between an agent and its tools.
**What it is not:** a sandbox. It cannot stop an agent that has a way around it.

Assumptions you must make true:

1. **The agent must not hold credentials that work without Epimetheus**, and its network must only reach the proxy. If it can call the API directly, nothing is gated.
2. **The agent must not be able to approve its own actions.** Three layers, strongest first; all rely on something the agent does not have:
   * **Approver key (recommended).** `epimetheus approvals keygen` creates an ed25519 key pair. The private key is stored encrypted with your passphrase (PBKDF2-HMAC-SHA256, 600k iterations, AES-256-GCM; `~/.config/epimetheus/approver.key` on Linux, `~/Library/Application Support/epimetheus/approver.key` on macOS, mode 0600) and is decrypted only inside a process separate from the proxy: the `approvals approve` command, or `epimetheus ui` for the single decision you confirm with your passphrase in the browser. Start the proxy with `--approver-pubkey <public key>`: the proxy holds **only the public key**, so there is no signing secret in its environment, memory or files for an agent to read, and it ignores every APPROVED decision without a valid signature (unsigned CLI calls, records written straight into the ledger, signatures of another key, or a signature copied from a different call). In this mode the inspector served by the proxy can reject but not approve. Use a passphrase of 12+ characters: anyone who can read the key file can try to guess it offline.
   * **Shared secret.** `EPIMETHEUS_APPROVAL_KEY` (HMAC) is a simpler variant that also keeps the inspector able to approve, but the secret then sits in the proxy's environment, which a same-user agent can usually read (`/proc/<pid>/environ` on Linux, `ps eww` on macOS). Prefer the approver key.
   * **Inspector token.** State-changing requests to the inspector need a random per-process token printed only on the operator's terminal in `http://127.0.0.1:8788/#token=…` (not stored, not in the agent's environment). The `X-Epimetheus-UI` header alone is not enough.

   `EPIMETHEUS_VAULT_KEY`, `EPIMETHEUS_APPROVAL_KEY` and `EPIMETHEUS_APPROVER_PASSPHRASE` are removed from the environment of the agent and MCP processes.

   What this does not stop: an agent running as the **same OS user** can still hijack your shell (aliases, `PATH`, rc files) to capture the passphrase you type, replace the `epimetheus` binary, or, where the OS allows it, attach to the proxy process and patch it. If the agent reads content you do not control or is otherwise not trusted, run it in the isolated setup described in [docs/ISOLATION.md](ISOLATION.md) (separate container with no internet route except the proxy, or a separate OS user), with no access to your shell, the data directory or the proxy process.
3. **Set `EPIMETHEUS_VAULT_KEY`** in any non-local setup. The auto-generated `vault.key` sits next to the vault and only protects against casual disclosure.
4. **Do not expose the proxy port** to untrusted networks (`--host` defaults to loopback). The proxy has no authentication of its own.

Data handling:

* The `Authorization`, `Proxy-Authorization`, `X-Api-Key`, `X-Auth-Token` and cookie headers are not written to the ledger; they go to the encrypted vault and appear as `vault://` references.
* Bodies are scrubbed **before** persistence: known secret formats (API keys of common providers such as OpenAI, Anthropic, GitHub, AWS and Slack, JWTs, PEM keys, bearer tokens), values under keys such as `password`/`token`/`secret` (in JSON, and as `key=value` in form bodies and query strings), high-entropy strings, and — by default — emails and Luhn-valid card numbers (`--scrub-pii=false` to disable). Scrubbing is heuristic; it can miss secrets and can redact harmless values. It does **not** currently detect IBANs, phone numbers, tax/ID codes, names or addresses. In a test run with sample credentials, emails and card numbers, none were found in `ledger.jsonl` or `blobs/` after scrubbing (checked with `grep -r`), but that is a sample, not a guarantee.
* Consequence for replay: replayed responses are the **scrubbed** bytes, not guaranteed byte-identical to upstream when something was redacted.
* Outbox payloads (needed to send later) are stored in the encrypted vault, not in blobs.
* The hash chain lets `epimetheus verify` detect modified records. It does not prevent someone with write access from rewriting or truncating the file, and such a change may go unnoticed.

Report vulnerabilities privately — see [SECURITY.md](../SECURITY.md).
