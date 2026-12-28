// Second test client for the interception prototype: plain Node, no dependencies.
// It uses the real service addresses; the proxy comes only from the environment.
const env = process.env;

async function call(label, url, { method = "GET", headers = {}, body } = {}) {
  const res = await fetch(url, { method, headers, body: body && JSON.stringify(body) });
  const text = await res.text();
  console.log(`${label} ${method} -> ${res.status}`);
  console.log(text.slice(0, 600));
}

const github = (path, opts = {}) =>
  call("GitHub", `https://api.github.com/repos/${env.REPO}${path}`, {
    ...opts,
    headers: { authorization: `Bearer ${env.GITHUB_TOKEN}`, accept: "application/vnd.github+json" },
  });

const supabase = (path, opts = {}) =>
  call("Supabase", `${env.SUPABASE_URL.replace(/\/+$/, "")}/rest/v1/${path}`, {
    ...opts,
    headers: { apikey: env.SUPABASE_KEY, "content-type": "application/json" },
  });

const [action, a, b, c] = process.argv.slice(2);
const actions = {
  list: () => github("/issues"),
  "delete-branch": () => github(`/git/refs/heads/${a}`, { method: "DELETE" }),
  claude: () =>
    call("Claude", "https://api.anthropic.com/v1/messages", {
      method: "POST",
      headers: { "x-api-key": env.ANTHROPIC_API_KEY, "anthropic-version": "2023-06-01", "content-type": "application/json" },
      body: { model: "claude-haiku-5-5", max_tokens: 100, messages: [{ role: "user", content: a ?? "Say hello" }] },
    }),
  "supabase-read": () => supabase(`${a}?select=*&limit=5`),
  "supabase-update": () => supabase(`${a}?id=eq.${encodeURIComponent(b)}`, { method: "PATCH", body: { name: c } }),
};

if (!actions[action]) {
  console.error("usage: list | delete-branch NAME | claude TEXT | supabase-read TABLE | supabase-update TABLE ID NEW_NAME");
  process.exit(2);
}
await actions[action]();
