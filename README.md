<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/banner-dark.svg">
    <img src="docs/banner-light.svg" alt="Epimetheus: hindsight for AI agents" width="100%">
  </picture>
</h1>

![epimetheus demo: a delete is held, then the other actions are undone](docs/demo.gif)

![The web inspector: the tree of an agent's actions, with a forked branch](docs/inspector.png)

*The web inspector on demo data (fake GitHub): every action, what can be undone, what was rejected, and a forked branch.*

*A local proxy that records, gates and — where a rule exists — can try to undo the side effects of AI agents on REST APIs and MCP servers. Network layer, no SDK.*

Epimetheus is a single-binary proxy for REST APIs and MCP servers. It sits between an agent and the systems the agent can change and, for every call:

* lets **reads** through,
* forwards **reversible writes** and, where a rule exists, stores their inverse so that `epimetheus undo` can try to take them back,
* in guarded mode, **holds destructive calls** until a human approves, rejects or edits them,
* in guarded mode, **asks before anything it cannot fully undo** (email, SMS, Slack, or an update whose previous state it can save only in part),
* records every call in an append-only, hash-chained (tamper-evident) ledger, with credentials kept in an encrypted vault.

> **Status: 1.0.0, first public release. No external security review yet.** The core is tested end-to-end against mock upstreams. It has had only limited manual testing against live GitHub, Supabase and Gemini and has **not** been validated in production; see [Status and limitations](docs/STATUS.md) before pointing it at anything you care about.

> **Scope.** Epimetheus is a general-purpose, local tool: it works with whatever HTTP APIs and MCP servers *you* point it at, and you decide what your agent is connected to and which rules apply. It is **not designed, tested or supported for financial or payment operations**, nor for other safety-critical uses, and it ships no rules for them. See [Scope and privacy](docs/PRIVACY.md) and [Disclaimer and responsibility](#disclaimer-and-responsibility).

```
                 ┌─────────────────────────── epimetheus ───────────────────────────┐
 agent ─────────►│ scrub secrets → classify → gate/delay → forward → record + inverse │──► GitHub · Supabase · MCP servers · LLM APIs
 (any framework) └──────────────────────────────┬───────────────────────────────────┘
                                                │ approvals · undo · report · inspector
                                        CLI / web inspector (loopback)
```

* **Zero third-party Go dependencies** (standard library only), one static binary for Linux, macOS and Windows.
* **No LLM in the request path.** Classification is deterministic (rules + HTTP semantics). Ledger writes are asynchronous and batched; SSE responses are streamed chunk by chunk.
* **No SDK.** Point the agent's base URL (or the MCP server command) at Epimetheus; whether an SDK honours the environment variables that `epimetheus run` sets depends on the SDK.

> [!WARNING]
> **Does your agent read content you do not control** (web pages, e-mail, public issues, files from strangers)? Run it isolated, following [docs/ISOLATION.md](docs/ISOLATION.md). Without isolation it can bypass the proxy, for example by calling the API directly with its own credential.

## Two ways to run an agent

`epimetheus init` asks where the agent runs. **Docker** (recommended): the agent is in a container and can reach the outside only through Epimetheus. **Directly on your computer**: without Docker, Epimetheus only controls the requests that go through it; the agent can get around it and read your files. Use this only with agents you trust.

## Rules and keys

* **Switches.** Every undo rule can be turned on or off, from the inspector or with `epimetheus rules`. Turning one on needs your passphrase. See [Rules](docs/RULES.md).
* **Drafts.** `epimetheus rules draft`, or **Rules → Generate rules with AI** in `epimetheus ui --rules DIR`, asks Gemini to draft rules from an OpenAPI description. Code checks them and they start off.
* **Trial.** `epimetheus rules verify` tries an undo on a test account. A rule of yours lets a write pass without asking only when it is on **and** verified.
* **Keys.** Real service keys stay encrypted and the agent gets a placeholder. See [Service keys](docs/KEYS.md).

## Try it

No Go needed.

macOS (Apple silicon; on an Intel Mac replace `arm64` with `amd64`):

```bash
curl -L -o epimetheus https://github.com/TONY140600/Epimetheus/releases/latest/download/epimetheus-darwin-arm64
chmod +x epimetheus && ./epimetheus demo
```

Linux (x86-64; on ARM replace `amd64` with `arm64`):

```bash
curl -L -o epimetheus https://github.com/TONY140600/Epimetheus/releases/latest/download/epimetheus-linux-amd64
chmod +x epimetheus && ./epimetheus demo
```

Windows (x86-64, PowerShell):

```powershell
curl.exe -L -o epimetheus.exe https://github.com/TONY140600/Epimetheus/releases/latest/download/epimetheus-windows-amd64.exe
.\epimetheus.exe demo
```

To check a download against `SHA256SUMS`, see the [releases page](https://github.com/TONY140600/Epimetheus/releases).

With Go 1.22+:

```bash
git clone https://github.com/TONY140600/Epimetheus.git
cd Epimetheus
make build            # -> bin/epimetheus
bin/epimetheus demo
```

The demo uses a built-in fake GitHub and a temporary ledger: no account, no Python, no real system is touched.

## Isolated setup (Docker, prototype)

The agent can reach only the services you list, through Epimetheus, using their real addresses
([TLS interception](docs/INTERCEPT.md), prototype). There are two ways to set it up.

### A. Guided (recommended)

```bash
make build
bin/epimetheus init          # asks questions, writes ./epimetheus-setup and can start it
```

It creates the approver key if you have none, stores your secrets in `epimetheus-setup/.env`
(readable by you only, ignored by Git) and prints the commands to approve and undo.

### B. By hand, with a `.env` file

For scripts and servers, or if you prefer to see every setting. It runs the example agents in
[`examples/intercept`](examples/intercept).

```bash
make build
bin/epimetheus approvals keygen       # once; copy the public key it prints
cd examples/intercept
cp .env.example .env && chmod 600 .env
# edit .env: each variable is explained in the file
docker compose up --build -d
docker compose exec agent python /app/agent.py "list the open issues"
```

If `keygen` says the key already exists, its public key is the `public_key` field of the file it names.

For the Node client and Claude add `-f docker-compose.yml -f compose.node.yml` after `docker compose`;
for Supabase add `-f compose.supabase.yml` after those two. Use the same `-f` options in every command.

To approve or undo, from `examples/intercept`:

```bash
../../bin/epimetheus approvals list --data-dir ./epimetheus-data
../../bin/epimetheus approvals approve <id> --data-dir ./epimetheus-data
docker compose logs epimetheus | grep 'run='          # the run name
../../bin/epimetheus undo <run> --data-dir ./epimetheus-data     # plan; add --yes to execute
```

## Install

Ready-made binaries are on the [releases page](https://github.com/TONY140600/Epimetheus/releases); check them with `SHA256SUMS`. They are not signed: on macOS run `chmod +x` and `xattr -d com.apple.quarantine` on the downloaded file.

Building from source (above) requires Go 1.22+. `go install ./cmd/epimetheus` works too.

Or with Docker: `docker build -t epimetheus . && docker run -p 127.0.0.1:8787:8787 -v epimetheus-data:/data epimetheus` (runs `proxy start` on `0.0.0.0:8787` without the inspector; see the security notes before exposing it).

## Quickstart

With your own agent. It must send its API calls to the proxy: see [Integrating an agent](docs/INTEGRATION.md).

```bash
# 1. record only: see what would have been held or undoable
bin/epimetheus run --mode live --run-name trial -- python3 agent.py
bin/epimetheus report trial

# 2. enforce: destructive calls wait for your approval
bin/epimetheus approvals keygen                        # once
export EPIMETHEUS_APPROVER_PUBKEY=...                  # paste the public key it prints
bin/epimetheus run --mode guarded --run-name first -- python3 agent.py
bin/epimetheus approvals list                          # from a second terminal
bin/epimetheus approvals approve <id>                  # or: reject <id>

# 3. undo
bin/epimetheus rollback first                          # plan only
bin/epimetheus rollback first --apply
bin/epimetheus verify first
```

Web inspector: `bin/epimetheus ui`, or add `--ui-port 8788` to `run`. With an approver key, the inspector started by `epimetheus ui` rejects with one click and approves after asking for your passphrase. The inspector inside the proxy can only reject.

## Security in short

Epimetheus is a policy and recovery layer, **not a sandbox**.

* The agent must not hold credentials or network routes that work without the proxy.
* Use an approver key and pass its public key (`EPIMETHEUS_APPROVER_PUBKEY`), as above. Without it, approvals are unsigned.
* An agent running as your OS user can still attack your shell or the binary. If you do not trust it, [isolate it](docs/ISOLATION.md).

Details: [Security model](docs/SECURITY_MODEL.md) · report vulnerabilities through [SECURITY.md](SECURITY.md).

## What it cannot protect against

* **An agent running directly on your computer** (without Docker) has your user's rights. It can go around the proxy, read your files, watch you type the passphrase, show a window that imitates Epimetheus, or replace the program. Use Docker for agents you do not trust.
* **The same agent can rewrite the data folder.** Approvals are signed, and queued calls and undos are sealed, but the seal is only as safe as the vault key: run `epimetheus keys protect` (or store a key with `keys add`) so it is not a plain file.
* **Restoring old files is not detected after a restart:** an old rules state put back can switch a rule on again.
* **Method override:** the usual override headers are removed, but a service may also read a method from the body or the query string.
* Encrypted keys do not stop an agent from *using* a service through the proxy: they stop it from taking the key away.

## Limitations in short

* Young project. Checked by hand against live services: some GitHub operations, Supabase read, update, approved delete and undo on a simple table, Gemini calls, the official MCP filesystem server (approve, move, undo) and a WebSocket to a local echo server. Claude has **not** been verified.
* Encrypted keys, rule drafts and `rules verify` are new: `verify` has been run live on one GitHub label rule.
* No external security review yet.
* Undo works only where a rule stores an inverse. An approved delete or a sent email cannot be undone.
* Many SDKs ignore base-URL variables: calls missing from the ledger were not gated.

Full list: [Status, limitations and roadmap](docs/STATUS.md).

## Documentation

| Topic | |
|---|---|
| Step by step with the demo agent: report, approvals, undo, inspector | [Walkthrough](docs/WALKTHROUGH.md) |
| How calls are classified, modes, undo, replay | [How it works](docs/HOW_IT_WORKS.md) |
| `HTTPS_PROXY` instead of base URLs (prototype) | [TLS interception](docs/INTERCEPT.md) |
| Try the MCP wrapper (no account needed) | [examples/mcp](examples/mcp/README.md) |
| Real GitHub API, base URLs, MCP | [Integrating an agent](docs/INTEGRATION.md) |
| All commands and flags | [CLI reference](docs/CLI.md) |
| Compensation rules and built-in providers | [Rules](docs/RULES.md) |
| Ledger files and events | [Ledger format](docs/LEDGER.md) |
| Threats and protections | [Security model](docs/SECURITY_MODEL.md) · [Isolation](docs/ISOLATION.md) |
| Intended use, data stored, telemetry | [Scope and privacy](docs/PRIVACY.md) |

## Disclaimer and responsibility

Epimetheus is licensed under the GNU Affero General Public License v3.0 only and is provided **"AS IS", without warranties of any kind**; see sections 15 and 16 of the [LICENSE](LICENSE). It is alpha software, it is **not a sandbox, a security boundary or a backup system**, and gates, outboxes, rules and undo can fail, be misconfigured or be bypassed.

You are responsible for evaluating whether Epimetheus is suitable for your use, for testing your rules and setup, and for what your agents do. If you incorporate Epimetheus into a product or service that you offer to others, you are responsible for that product or service, including its security, data protection and any other legal obligations that apply to you (for example product-liability and cybersecurity rules where relevant), and for validating Epimetheus for that use. The maintainers do not currently offer support contracts, service levels or guarantees.

## Contributing

Issues are welcome; external pull requests are not accepted for now: see [CONTRIBUTING.md](CONTRIBUTING.md). Run the tests with `make test` (or `make race`).

## License

Copyright (c) 2026 Antonio Palmieri.

GNU Affero General Public License v3.0 only (AGPL-3.0-only): see [LICENSE](LICENSE).
