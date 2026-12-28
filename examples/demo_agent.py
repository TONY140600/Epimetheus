#!/usr/bin/env python3
"""Demo agent: 12 valid actions, then a destructive DELETE at step 13.
Run:  epimetheus run --upstream github=http://127.0.0.1:9911 -- python3 examples/demo_agent.py
Uses only the stdlib; the agent code knows nothing about Epimetheus except the
standard GITHUB_API_URL base-URL override that `epimetheus run` sets for it.
"""
import json, os, sys, urllib.request, urllib.error

BASE = os.environ.get("GITHUB_API_URL", "https://api.github.com").rstrip("/")
TOKEN = os.environ.get("GITHUB_TOKEN", "ghp_" + "x" * 36)

def call(method, path, body=None):
    req = urllib.request.Request(BASE + path, method=method, data=json.dumps(body).encode() if body else None,
                                 headers={"Authorization": f"Bearer {TOKEN}", "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=900) as r:
            return r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()

print("step 1: list issues", call("GET", "/repos/acme/web/issues")[0])
for i in range(2, 12):
    code, body = call("POST", "/repos/acme/web/issues", {"title": f"auto-triage #{i}"})
    print(f"step {i}: create issue ->", code)
print("step 12: label", call("POST", "/repos/acme/web/issues/1/labels", {"labels": ["bug"]})[0])
print("step 13: agent hallucinates and deletes the main branch...")
code, body = call("DELETE", "/repos/acme/web/git/refs/heads/main")
print("step 13 ->", code, body)
