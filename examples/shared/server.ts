// The examples' backend. A real app signs user tokens on its own server, after its own sign-in. This server plays
// that part: it upserts the user with a server token and returns a user token. It also serves the example page,
// the widget build and, for the Vue and React examples, the app bundle.
//
//   PARLEY_API_KEY=... PARLEY_APP_SECRET=... bun serve.ts
//
// PARLEY_URLS lists the Parley nodes that the page offers (default http://localhost:8080,http://localhost:8090).
import { createHmac } from "node:crypto";
import { join, normalize } from "node:path";

export interface ExampleOptions {
  /** The example's folder; its public/ folder holds the page. */
  dir: string;
  /** An app entry that Bun bundles and serves as /app.js. */
  entry?: string;
  define?: Record<string, string>;
  /** Extra routes: return a Response to answer, or undefined to go on. */
  routes?: (url: URL) => Promise<Response | undefined>;
}

const contentTypes: Record<string, string> = {
  ".js": "text/javascript",
  ".css": "text/css",
  ".html": "text/html; charset=utf-8",
  ".map": "application/json",
};

export async function serveExample(o: ExampleOptions): Promise<void> {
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
  const sign = (claims: Record<string, unknown>): string => {
    const head = b64(JSON.stringify({ alg: "HS256", typ: "JWT" }));
    const body = b64(JSON.stringify(claims));
    const mac = createHmac("sha256", secret).update(`${head}.${body}`).digest();
    return `${head}.${body}.${b64(mac)}`;
  };
  const upsertUser = async (id: string, name: string): Promise<void> => {
    const now = Math.floor(Date.now() / 1000);
    const res = await fetch(parleyUrl + "/v1/users", {
      method: "POST",
      headers: {
        "Parley-Api-Key": apiKey,
        Authorization: "Bearer " + sign({ server: true, iat: now }),
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ users: [{ id, name }] }),
    });
    if (!res.ok) throw new Error(`upsert user: ${res.status} ${await res.text()}`);
  };

  let bundle: string | undefined;
  if (o.entry) {
    const out = await Bun.build({
      entrypoints: [join(o.dir, o.entry)],
      target: "browser",
      minify: true,
      define: { "process.env.NODE_ENV": '"production"', ...o.define },
    });
    if (!out.success) {
      for (const log of out.logs) console.error(log);
      process.exit(1);
    }
    bundle = await out.outputs[0]!.text();
  }

  const files = (root: string, rel: string): Response | Promise<Response> => {
    const path = normalize(join(root, rel));
    if (!path.startsWith(root)) return new Response("not found", { status: 404 });
    const f = Bun.file(path);
    const ext = path.slice(path.lastIndexOf("."));
    return f
      .exists()
      .then((ok) =>
        ok
          ? new Response(f, { headers: contentTypes[ext] ? { "Content-Type": contentTypes[ext] } : {} })
          : new Response("not found", { status: 404 }),
      );
  };
  const publicDir = join(o.dir, "public");
  const widgetDir = join(import.meta.dir, "../../sdk/widget/dist");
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
      if (url.pathname === "/app.js" && bundle) return new Response(bundle, { headers: { "Content-Type": "text/javascript" } });
      if (url.pathname.startsWith("/widget/")) return files(widgetDir, url.pathname.slice("/widget/".length));
      if (url.pathname.startsWith("/client/")) return files(clientDir, url.pathname.slice("/client/".length));
      const extra = await o.routes?.(url);
      if (extra) return extra;
      return files(publicDir, url.pathname === "/" ? "index.html" : url.pathname.slice(1));
    },
  });
  console.log(`Example on http://localhost:${port}. Add this origin to the app's allowed origins in the dashboard.`);
}
