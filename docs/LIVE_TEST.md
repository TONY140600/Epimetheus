# Live test checklist (GitHub sandbox)

Use a throwaway repository and a fine-grained token limited to it (Issues, Pull requests, Contents: read/write). Never use a token that can reach real repositories.

```bash
export GH_TOKEN=github_pat_...            # sandbox token
epimetheus proxy start --mode guarded --upstream github=https://api.github.com --hold-timeout 2m
# in another shell:
B=http://127.0.0.1:8787/github
H="Authorization: Bearer $GH_TOKEN"
```

1. **Create / undo / rollback.** `curl -X POST $B/repos/OWNER/REPO/issues -H "$H" -H "Content-Type: application/json" -d '{"title":"epimetheus test"}'`, then add a label and a comment. Run `epimetheus runs list`, `epimetheus undo <run> --last 1`, `epimetheus rollback <run> --dry-run` and `--apply`. Check on github.com: issue closed as "not planned", label removed, comment deleted. Note any mismatch with the built-in rules.
2. **Branch create/delete.** `POST /git/refs` with a test branch, then rollback (should `DELETE /git/refs/heads/...`). Then `DELETE` a branch directly: it must be held.
3. **Approve / reject / modify.** With a call held, run `epimetheus approvals list`, then `approve`, `reject --reason x`, and `approve --set-body file.json`. Confirm on GitHub what actually happened.
4. **Timeout.** Leave a held call alone for `--hold-timeout`: expect `504` and nothing executed.
5. **Upstream error.** Call an endpoint that fails (for example a nonexistent repo): the error must pass through unchanged and no compensation may be recorded.
6. **Proxy dies mid-flight.** `kill -9` the proxy while a call is held; nothing must execute. Restart and run `epimetheus verify <run>`.
7. **Concurrency.** Fire ~50 parallel issue creations, then `rollback --apply` and count the closed issues on GitHub (rate limits and secondary limits may show up here).
8. **Bypass.** From the agent's environment, call `https://api.github.com` directly with the agent's credential. If it works, nothing is gated: remove that credential or the route.
9. **Self-approval.** `epimetheus approvals keygen`, then start the proxy with `--approver-pubkey <key>`. From the agent's environment try: `curl -X POST -H "X-Epimetheus-UI: 1" http://127.0.0.1:8788/api/approvals/<id>/approve` (must be 403); `epimetheus approvals approve <id>` without the key file (the proxy logs "IGNORED approval", the call does not run); editing `.epimetheus/` by hand (same). Then approve as the operator with the passphrase and confirm the call runs. Finally check what the agent can still read: your shell history/rc files, `ps eww`, `/proc/<proxy pid>/`, the key file (encrypted). If the agent can alter your shell or attach to the proxy, run it as another user or in a container.
10. **SDK honours the base URL.** Run your real agent, then `epimetheus runs inspect <run> --tree`: every call it made must be listed. Compare with GitHub's audit log / webhook deliveries to find calls that skipped the proxy.
11. **Client timeouts.** Check that the agent's HTTP timeout is longer than `--hold-timeout`.
12. **GraphQL / `gh` CLI.** `gh` uses GraphQL heavily and every `/graphql` POST is held by default. Decide whether to add allow rules before using it.
