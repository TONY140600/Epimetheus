#!/usr/bin/env python3
"""Minimal fake MCP server (stdio) used by the e2e tests."""
import sys, json, os
n = 0
def log(s):
    with open(os.environ.get("FAKE_LOG", os.devnull), "a") as f:
        f.write(s + "\n")
for line in sys.stdin:
    m = json.loads(line)
    if "id" not in m:
        continue
    method = m["method"]
    if method == "initialize":
        res = {"protocolVersion": "2025-03-26", "capabilities": {"tools": {}}, "serverInfo": {"name": "fake", "version": "1"}}
    elif method == "tools/list":
        res = {"tools": [{"name": "get_ticket", "annotations": {"readOnlyHint": True}}, {"name": "create_ticket"},
                         {"name": "delete_ticket"}, {"name": "drop_table"}]}
    elif method == "tools/call":
        name = m["params"]["name"]; args = m["params"].get("arguments") or {}
        log(name + " " + json.dumps(args, sort_keys=True))
        if name == "create_ticket":
            n += 1
            res = {"content": [{"type": "text", "text": json.dumps({"id": n})}]}
        else:
            res = {"content": [{"type": "text", "text": "ok"}]}
    else:
        res = {}
    print(json.dumps({"jsonrpc": "2.0", "id": m["id"], "result": res}), flush=True)
