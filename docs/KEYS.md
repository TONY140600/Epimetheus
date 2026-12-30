# Service keys

The agent gets a placeholder (`epi_…`); the real key stays encrypted and is put back only as a request leaves for that service.

## Move a key

1. Terminal: `epimetheus keys add github`, or the inspector: **Rules → Service keys**.
2. Put the placeholder where the agent had the real key.
3. Restart the proxy.

For a Docker setup: `epimetheus keys import --setup DIR` rewrites `DIR/.env`, then `docker compose up --build -d` and `epimetheus unlock --setup DIR` (after every restart of the proxy). Run `epimetheus init` again first if the setup is older than this feature.

On the first key, `vault.key` is moved into the encrypted file, so undoing needs the passphrase. There is no way back and no recovery of a forgotten passphrase: copy the data folder before.

## Rotate a key

When a service answers 401 to a call that carried one of these keys (for Gemini and other Google APIs also 400 with reason `API_KEY_INVALID`), Epimetheus reports the key as **rejected**: in the log, with a desktop notification, in the inspector under **Rules → Service keys**, and beside an undo that failed for this reason. The agent still gets the service's own answer and nothing is retried.

"Rejected" does not always mean expired or revoked. Supabase, for one, also answers 401 for missing permissions (RLS) or an expired user token. A 403 is ignored.

1. Create the new key at the service.
2. Terminal: `epimetheus keys add <service> --data-dir DIR` (the address is kept), or the inspector: **Rules → Service keys**. The placeholder stays the same: nothing to change in the agent.
3. Restart the proxy (Docker: `docker compose restart`, then `epimetheus unlock --setup SETUP`). Until then it still uses the old key.
4. Revoke the old key at the service, if it is not revoked already.

The report is cleared when the key is replaced or removed, or when the service accepts it again. It is announced once, until then. Only the service name, the status, the time of the first refusal and a replacement counter are written, in `key_status.json` in the data folder.

This covers only the keys added as service keys, and HTTP calls: not the credentials of an MCP server, nor keys the agent holds itself. On a computer that cannot show notifications the message is printed. In Docker, run `epimetheus notify --data-dir SETUP/epimetheus-data` on the host to be notified.

## Clean up

- Search for leftovers: `grep -rlE "github_pat_|ghp_|AIza|sk-" . --exclude-dir=.git`
- Replace every key that was ever in a file the agent could read, in a chat, in a shell history or in a shared archive: revoke it at the service and add the new one.
