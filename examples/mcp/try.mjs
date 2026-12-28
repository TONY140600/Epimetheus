// A tiny MCP client that drives the official filesystem server through Epimetheus.
// It only touches examples/mcp/sandbox. Run from the repository root:
//   export EPIMETHEUS_APPROVER_PUBKEY=<public key printed by `bin/epimetheus approvals keygen`>
//   bin/epimetheus rules enable fs_move_file --rules examples/mcp/rules.yaml --data-dir examples/mcp/data
//   node examples/mcp/try.mjs
import { spawn } from "node:child_process";
import { mkdirSync, writeFileSync, readdirSync, rmSync } from "node:fs";
import { createInterface } from "node:readline";
import { resolve } from "node:path";

const sandbox = resolve("examples/mcp/sandbox");
rmSync(sandbox, { recursive: true, force: true });
mkdirSync(sandbox, { recursive: true });
writeFileSync(`${sandbox}/a.txt`, "hello\n");

const proxy = spawn("bin/epimetheus", ["mcp", "--data-dir", "examples/mcp/data", "--rules", "examples/mcp/rules.yaml",
  "--hold-timeout", "5m", "--", "npx", "-y", "@modelcontextprotocol/server-filesystem@2.4.2", sandbox],
  { stdio: ["pipe", "pipe", "inherit"] });

const waiting = new Map();
createInterface({ input: proxy.stdout }).on("line", (l) => {
  const m = JSON.parse(l);
  if (m.method && m.id !== undefined) // a request from the server, such as roots/list
    return send({ jsonrpc: "2.0", id: m.id, error: { code: -32601, message: "not supported" } });
  waiting.get(m.id)?.(m);
});
const send = (m) => proxy.stdin.write(JSON.stringify(m) + "\n");
let id = 0;
const rpc = (method, params) => new Promise((done) => { waiting.set(++id, done); send({ jsonrpc: "2.0", id, method, params }); });
const tool = async (label, name, args) => {
  console.log(`\n== ${label}: ${name}`);
  const r = await rpc("tools/call", { name, arguments: args });
  console.log((r.result?.content?.[0]?.text ?? JSON.stringify(r.error)).slice(0, 300));
};

await rpc("initialize", { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "try", version: "1" } });
send({ jsonrpc: "2.0", method: "notifications/initialized" });
await rpc("tools/list", {});
await tool("1. read (passes)", "list_directory", { path: sandbox });
console.log("\nSteps 2 and 3 WAIT for you. In a second terminal, from the repository root:");
console.log("  bin/epimetheus approvals list --data-dir examples/mcp/data");
console.log("  bin/epimetheus approvals approve <id> --data-dir examples/mcp/data     (or: reject <id>)");
await tool("2. move (held: rule not verified; approve it and the undo is stored)", "move_file", { source: `${sandbox}/a.txt`, destination: `${sandbox}/b.txt` });
await tool("3. write (held)", "write_file", { path: `${sandbox}/new.txt`, content: "written by the agent\n" });
console.log("\nFiles now:", readdirSync(sandbox).join(", "));
proxy.stdin.end();
proxy.on("exit", () => console.log("To undo the move: bin/epimetheus undo <run> --seq 2 --data-dir examples/mcp/data --yes   (<run> is in the first line above)"));
