// The example's backend. A real app signs user tokens on its own server, after its own sign-in.
// This server plays that part: it upserts the user with a server token and returns a user token.
//
//   PARLEY_API_KEY=... PARLEY_APP_SECRET=... bun serve.ts
//
// PARLEY_URLS lists the Parley nodes that the page offers (default http://localhost:8080,http://localhost:8090).
import { createHmac } from "node:crypto";
import { join } from "node:path";

const nodes = (process.env.PARLEY_URLS ?? "http://localhost:8080,http://localhost:8090")
  .split(",")
  .map((u) => u.trim().replace(/\/+$/, ""))
  .filter(Boolean);
const parleyUrl = nodes[0];
const apiKey = process.env.PARLEY_API_KEY ?? "";
const secret = process.env.PARLEY_APP_SECRET ?? "";
const port = Number(process.env.PORT ?? 5173);
if (!apiKey || !secret) {
  console.error("Set PARLEY_API_KEY and PARLEY_APP_SECRET. The dashboard shows both when you create an app.");
  process.exit(1);
}

const b64 = (v: string | Buffer) => Buffer.from(v).toString("base64url");
function sign(claims: Record<string, unknown>): string {
  const head = b64(JSON.stringify({ alg: "HS256", typ: "JWT" }));
  const body = b64(JSON.stringify(claims));
  const mac = createHmac("sha256", secret).update(`${head}.${body}`).digest();
  return `${head}.${body}.${b64(mac)}`;
}

async function upsertUser(id: string, name: string): Promise<void> {
  const now = Math.floor(Date.now() / 1000);
  const res = await fetch(parleyUrl + "/v1/users", {
    method: "POST",
    headers: { "Parley-Api-Key": apiKey, Authorization: "Bearer " + sign({ server: true, iat: now }), "Content-Type": "application/json" },
    body: JSON.stringify({ users: [{ id, name }] }),
  });
  if (!res.ok) throw new Error(`upsert user: ${res.status} ${await res.text()}`);
}

const publicDir = join(import.meta.dir, "public");
const clientDir = join(import.meta.dir, "../../sdk/client/dist");

Bun.serve({
  port,
  async fetch(req) {
    const url = new URL(req.url);
    if (url.pathname === "/token" && req.method === "POST") {
      const { user_id, name } = (await req.json()) as { user_id?: string; name?: string };
      if (!user_id || !/^[A-Za-z0-9_.@-]{1,64}$/.test(user_id))
        return Response.json({ error: "user_id: 1 to 64 of A-Z a-z 0-9 _ . @ -" }, { status: 400 });
      try {
        await upsertUser(user_id, name || user_id);
      } catch (err) {
        return Response.json({ error: String(err) }, { status: 502 });
      }
      const now = Math.floor(Date.now() / 1000);
      return Response.json({ token: sign({ user_id, iat: now, exp: now + 3600 }), api_key: apiKey });
    }
    if (url.pathname === "/servers") return Response.json(nodes);
    if (url.pathname.startsWith("/client/")) {
      const f = Bun.file(join(clientDir, url.pathname.slice("/client/".length)));
      if (await f.exists()) return new Response(f, { headers: { "Content-Type": "text/javascript" } });
      return new Response("Run `bun run build` in sdk/client first.", { status: 404 });
    }
    const name = url.pathname === "/" ? "index.html" : url.pathname.slice(1);
    if (name.includes("..")) return new Response("not found", { status: 404 });
    const f = Bun.file(join(publicDir, name));
    return (await f.exists()) ? new Response(f) : new Response("not found", { status: 404 });
  },
});
console.log(`Example on http://localhost:${port}. Add this origin to the app's allowed origins in the dashboard.`);
