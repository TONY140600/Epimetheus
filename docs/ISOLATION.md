# Running an agent you do not trust

Use this when the agent reads content you do not control (web pages, e-mail, public issues, files from strangers). Such content can carry instructions that the agent may follow (prompt injection). Running the agent as your own user on your own machine leaves it several ways around Epimetheus (see "What this does not stop" in the README). Isolation closes them.

## What isolation adds

| Without isolation (same user) | With the setup below |
|---|---|
| The agent can call `api.github.com` directly with its credential and skip the proxy | The agent container has no route to the internet; its only reachable host is the proxy |
| It can read or write the ledger and the approvals | It has no access to the data directory (a volume mounted only in the proxy container) |
| It can read your approver key file or capture your passphrase from your shell | The key stays on the host; the agent has no access to your shell or home directory |
| It can replace the `epimetheus` binary or attach to the proxy process | The proxy runs in another container with its own process space |

## Setup (Docker Compose)

`examples/isolated/docker-compose.yml` runs two containers:

* `epimetheus`: the proxy, on two networks (one internal, one with internet access), with the data directory as a bind mount and only the **public** approver key.
* `agent`: your agent, on the internal network only, read-only filesystem, no capabilities.

1. On the host: `epimetheus approvals keygen`, then `export EPIMETHEUS_APPROVER_PUBKEY=<public key>`.
2. Edit the compose file: set your agent image and the base URLs your SDK needs. Add an `--upstream NAME=URL` line for every provider the agent must reach: with `--only-listed` (set in the file) every other provider is blocked. A destination is a whole service, not one repository or recipient, so also limit the token you give the agent.
3. `docker compose up --build`.
4. Approve from the **host**, not from inside a container: `epimetheus approvals list --data-dir ./epimetheus-data`, then `epimetheus approvals approve <id> --data-dir ./epimetheus-data` (asks for your passphrase). The proxy image is minimal and cannot hide the passphrase while you type it; the host binary can.

Check it, do not assume it:

```bash
docker compose exec agent sh -c 'wget -qO- --timeout=5 https://api.github.com || echo "no direct access (good)"'
docker compose exec agent sh -c 'ls /data 2>&1'     # must not exist
```

## Alternative without Docker (Linux)

Run the proxy as one user and the agent as another (`sudo -u agent ...`), with the data directory `chmod 700` and owned by the proxy user, and the key file in the operator's home (mode 600, home not readable by `agent`). Block the agent user's direct internet access with a firewall rule on its UID (for example an nftables or iptables `owner --uid-owner` rule that only allows connections to the proxy port). Without that rule the agent can still bypass the proxy over the network.

## What this does not stop

* **Never** mount `/var/run/docker.sock`, use `privileged`, `network_mode: host` or mount the data directory or your key directory into the agent container: each of these gives the agent control of your machine or of Epimetheus.
* The agent still holds whatever credential you gave it (for example a GitHub token). It cannot use it outside the proxy, but it can use it through the proxy for anything the rules allow, so give it a token with minimal scope. Epimetheus does not yet inject credentials itself.
* Anything the rules allow without approval is not gated. Isolation protects Epimetheus, not the quality of your rules.
* A container is not a perfect boundary: kernel and runtime vulnerabilities exist. For hostile workloads use a VM or a dedicated machine.
* Whatever you approve, you approve: a prompt-injected agent can also try to persuade you (via the `reason` shown in the approval). Read what you approve.
* This setup has been tried only with the example Gemini agent: treat the compose file as a starting point and run the two checks above on your own image.
