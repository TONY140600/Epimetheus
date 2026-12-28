# Service keys

The agent gets a placeholder (`epi_…`); the real key stays encrypted and is put back only as a request leaves for that service.

## Move a key

1. Terminal: `epimetheus keys add github`, or the inspector: **Rules → Service keys**.
2. Put the placeholder where the agent had the real key.
3. Restart the proxy.

For a Docker setup: `epimetheus keys import --setup DIR` rewrites `DIR/.env`, then `docker compose up --build -d` and `epimetheus unlock --setup DIR` (after every restart of the proxy). Run `epimetheus init` again first if the setup is older than this feature.

On the first key, `vault.key` is moved into the encrypted file, so undoing needs the passphrase. There is no way back and no recovery of a forgotten passphrase: copy the data folder before.

## Clean up

- Search for leftovers: `grep -rlE "github_pat_|ghp_|AIza|sk-" . --exclude-dir=.git`
- Replace every key that was ever in a file the agent could read, in a chat, in a shell history or in a shared archive: revoke it at the service and add the new one.
