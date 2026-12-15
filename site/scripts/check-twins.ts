// Checks the built site as an agent reads it (SCN-AGT-008): every page answers Accept: text/markdown with its twin
// through the Pages middleware, and llms.txt links every twin.
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { onRequest } from "../functions/_middleware.ts";

const dist = join(import.meta.dir, "..", "dist");
const assets = {
  async fetch(req: Request | URL): Promise<Response> {
    const path = new URL(req instanceof Request ? req.url : req).pathname;
    const file = join(dist, path.endsWith("/") ? path + "index.html" : path);
    return existsSync(file) ? new Response(readFileSync(file)) : new Response("not found", { status: 404 });
  },
};
const llms = readFileSync(join(dist, "llms.txt"), "utf8");
const links = [...llms.matchAll(/\]\((https?:\/\/[^)]+\.md)\)/g)].map((m) => new URL(m[1]!).pathname);
if (links.length < 10) throw new Error(`llms.txt lists ${links.length} pages`);
let failures = 0;
for (const twin of links) {
  const page = twin === "/index.md" ? "/" : twin.replace(/\.md$/, "/");
  for (const [path, accept] of [
    [page, "text/markdown"],
    [twin, "*/*"],
  ] as const) {
    const req = new Request("https://docs.test" + path, { headers: { Accept: accept } });
    const res = await onRequest({ request: req, env: { ASSETS: assets }, next: () => assets.fetch(req) });
    const body = await res.text();
    if (!res.ok || !res.headers.get("Content-Type")?.startsWith("text/markdown") || !body.startsWith("# ")) {
      console.error(`${path} (Accept ${accept}): ${res.status} ${res.headers.get("Content-Type")}`);
      failures++;
    }
  }
}
const html = await onRequest({
  request: new Request("https://docs.test/guides/webhooks/", { headers: { Accept: "text/html" } }),
  env: { ASSETS: assets },
  next: () => assets.fetch(new URL("https://docs.test/guides/webhooks/")),
});
if (!(await html.text()).includes("<html")) failures++;
if (!readFileSync(join(dist, "llms-full.txt"), "utf8").includes("# Webhooks")) failures++;
if (failures) process.exit(1);
console.log(`check-twins: ${links.length} pages answer as Markdown`);
