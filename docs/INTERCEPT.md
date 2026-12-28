# TLS interception (prototype)

Clients reach services through `HTTPS_PROXY` with their real addresses; no per-SDK base URL.
Only the `--upstream` hosts are reachable. Everything else is refused.

## Flags
| Flag | Meaning |
|---|---|
| `--intercept-port N` | forward-proxy port. Needs `--only-listed` and `--ca-out` |
| `--ca-out FILE` | where the public certificate is written |
| `--allow-websocket NAME` | allow WebSockets to that upstream (see below) |

## Client settings
| Client | Variables |
|---|---|
| Python, curl | `HTTPS_PROXY`, `SSL_CERT_FILE` (curl: `CURL_CA_BUNDLE`), `REQUESTS_CA_BUNDLE` for requests |
| Node 22.21+ / 24 | `HTTPS_PROXY`, `NODE_USE_ENV_PROXY=1`, `NODE_EXTRA_CA_CERTS` |

The provider **name** selects the rules: use `github`, `supabase`, `gemini`, `anthropic`, `openai`.
An unknown write is held for approval and cannot be undone.

## Guided setup
`epimetheus init` writes the Docker setup for you (see the README).

## Docker
See `examples/intercept/`. Base file: Python agent, GitHub and Gemini. `compose.node.yml` adds a Node
client and Claude; `compose.supabase.yml` adds Supabase. Put secrets in `.env` (never commit it).

## Security
- The CA private key is used at start and then discarded. The certificate only covers the listed names.
- A restart creates a new certificate: restart client processes too.
- The network must give the client no other route out (`internal: true`), or it can skip the proxy.

## WebSocket
Off by default. With `--allow-websocket`, opening a connection needs approval in `guarded` mode and only the
opening is recorded. **Messages are not inspected, filtered or undone.** An approved connection stays open
until one side closes it. If the client gives up while waiting, approve with `--grant 10m` and reconnect.

## Not supported
Direct database connections, SMTP, certificate-pinning clients, HTTP/2-only clients (gRPC).
