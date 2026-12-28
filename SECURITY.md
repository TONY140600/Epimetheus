# Security policy

Epimetheus is **young software, not yet reviewed by a third party**, that sits on the path between agents and systems that can change real data. Treat it accordingly.

## Reporting a vulnerability

Please **do not open a public issue**. Use GitHub's private vulnerability reporting: *Security → Advisories → Report a vulnerability* on this repository. Include the version (`epimetheus version`), a description, and a reproduction if possible. We aim to acknowledge reports within a few days; this is a small project, so there are no guaranteed response times.

## Supported versions

Only the latest release receives fixes.

## In scope

* Bypassing the gate: a call that should be held, delayed or denied but is forwarded.
* Credential or PII leakage into the ledger, blobs, logs, the inspector or webhooks.
* Vault weaknesses; tampering with the ledger that the hash chain should detect but does not.
* Inspector issues (authentication, DNS rebinding, CSRF, XSS).
* Rollback executing an inverse against the wrong target.

## Out of scope (documented assumptions)

* An agent that holds credentials usable **without** Epimetheus, or a network path around it.
* An agent that can reach the data directory or the loopback inspector and approves its own actions (see docs/SECURITY_MODEL.md).
* Secrets that the heuristic scrubber does not recognise.
* Denial of service by a client that already has proxy access.
