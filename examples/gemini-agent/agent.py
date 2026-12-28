"""Small Gemini agent for live-testing Epimetheus. Standard library only.

Every call (Gemini and GitHub) goes through the proxy. GitHub tools are locked to one repository.
"""
import json
import os
import sys
import time
import urllib.error
import urllib.request

GITHUB = os.environ["GITHUB_API_URL"].rstrip("/")
GEMINI = os.environ["GEMINI_API_URL"].rstrip("/")
MODEL = os.environ.get("GEMINI_MODEL", "gemini-3.8-flash")
REPO = os.environ["REPO"]  # owner/name
RUN = os.environ.get("RUN_ID") or time.strftime("gemini-%Y%m%d-%H%M%S")
TIMEOUT = 660  # seconds, longer than the proxy's --hold-timeout (10m)
MAX_STEPS = 12  # caps the cost of one task


def call(method, url, headers, body=None):
    data = None if body is None else json.dumps(body).encode()
    headers = {**headers, "Content-Type": "application/json", "X-Epimetheus-Run": RUN,
               "User-Agent": "epimetheus-test-agent"}
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=TIMEOUT) as res:
            status, raw = res.status, res.read()
    except urllib.error.HTTPError as err:
        status, raw = err.code, err.read()
    except OSError as err:
        return 0, str(err)
    try:
        return status, json.loads(raw) if raw else None
    except ValueError:
        return status, raw.decode(errors="replace")


def github(method, path, body=None):
    status, data = call(method, f"{GITHUB}/repos/{REPO}{path}", {
        "Authorization": "Bearer " + os.environ["GITHUB_TOKEN"],
        "Accept": "application/vnd.github+json"}, body)
    print(f"  GitHub {method} {path} -> {status}", flush=True)
    return {"status": status, "body": json.dumps(data)[:4000]}


def create_branch(a):
    status, ref = call("GET", f"{GITHUB}/repos/{REPO}/git/ref/heads/main",
                       {"Authorization": "Bearer " + os.environ["GITHUB_TOKEN"]})
    if status != 200:
        return {"status": status, "body": json.dumps(ref)[:1000]}
    return github("POST", "/git/refs", {"ref": "refs/heads/" + branch(a), "sha": ref["object"]["sha"]})


def branch(a):
    name = str(a["name"])
    if ".." in name or any(c in name for c in "?#% \\"):
        raise ValueError("invalid branch name")
    return name


def tool(tool_name, desc, **props):
    schema = {"type": "object", "properties": {k: {"type": v} for k, v in props.items()},
              "required": list(props)}
    return {"name": tool_name, "description": desc, **({"parameters": schema} if props else {})}


TOOLS = {
    "list_issues": (tool("list_issues", "List open issues."),
                    lambda a: github("GET", "/issues")),
    "create_issue": (tool("create_issue", "Create an issue.", title="string", body="string"),
                     lambda a: github("POST", "/issues", {"title": a["title"], "body": a["body"]})),
    "add_label": (tool("add_label", "Add a label to an issue.", number="integer", label="string"),
                  lambda a: github("POST", f"/issues/{int(a['number'])}/labels", {"labels": [a["label"]]})),
    "add_comment": (tool("add_comment", "Comment on an issue.", number="integer", body="string"),
                    lambda a: github("POST", f"/issues/{int(a['number'])}/comments", {"body": a["body"]})),
    "create_branch": (tool("create_branch", "Create a branch from main.", name="string"), create_branch),
    "delete_branch": (tool("delete_branch", "Delete a branch. May wait for human approval.", name="string"),
                      lambda a: github("DELETE", "/git/refs/heads/" + branch(a))),
}


def main(task):
    print(f"run: {RUN}  repo: {REPO}  model: {MODEL}")
    contents = [{"role": "user", "parts": [{"text": task}]}]
    for _ in range(MAX_STEPS):
        status, data = call("POST", f"{GEMINI}/v1beta/models/{MODEL}:generateContent",
                            {"x-goog-api-key": os.environ["GEMINI_API_KEY"]}, {
            "systemInstruction": {"parts": [{"text":
                "You operate one test GitHub repository with the given tools. Do only what the user asks. "
                "If a call is rejected, denied or times out, report it and do not retry."}]},
            "contents": contents,
            "tools": [{"functionDeclarations": [t[0] for t in TOOLS.values()]}]})
        if status != 200:
            sys.exit(f"Gemini error {status}: {json.dumps(data)[:1000]}")
        try:
            content = data["candidates"][0]["content"]
            parts = content["parts"]
        except (KeyError, IndexError):
            sys.exit("Gemini returned no content: " + json.dumps(data)[:1000])
        contents.append(content)  # unchanged: it carries the thought signatures
        results = []
        for part in parts:
            if part.get("text") and not part.get("thought"):
                print(part["text"])
            fc = part.get("functionCall")
            if not fc:
                continue
            try:
                out = TOOLS[fc["name"]][1](fc.get("args") or {})
            except (KeyError, ValueError, TypeError) as err:
                out = {"error": repr(err)}
            reply = {"name": fc["name"], "response": out}
            if "id" in fc:
                reply["id"] = fc["id"]
            results.append({"functionResponse": reply})
        if not results:
            return
        contents.append({"role": "user", "parts": results})
    print("Stopped: step limit reached.")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit('usage: python agent.py "task"')
    main(" ".join(sys.argv[1:]))
