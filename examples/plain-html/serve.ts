// The plain HTML example: the widget from a script tag, with no build step. See ../shared/server.ts.
import { readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { compile } from "tailwindcss";
import { serveExample } from "../shared/server.ts";

// host.html shows the widget in a page that has Tailwind of its own and a global button rule.
async function tailwind(): Promise<string> {
  const pkg = dirname(Bun.resolveSync("tailwindcss/package.json", import.meta.dir));
  const compiler = await compile('@import "tailwindcss";', {
    loadStylesheet: async (id, base) => {
      const path = id === "tailwindcss" ? join(pkg, "index.css") : id.startsWith("tailwindcss/") ? join(pkg, id.slice(12)) : join(base, id);
      return { path, base: dirname(path), content: await readFile(path, "utf8") };
    },
  });
  const page = await readFile(join(import.meta.dir, "public/host.html"), "utf8");
  const candidates = [...page.matchAll(/class="([^"]+)"/g)].flatMap((m) => m[1]!.split(/\s+/));
  return compiler.build(candidates);
}

let css: Promise<string> | undefined;

await serveExample({
  dir: import.meta.dir,
  routes: async (url) => {
    if (url.pathname !== "/tailwind.css") return undefined;
    css ??= tailwind();
    return new Response(await css, { headers: { "Content-Type": "text/css" } });
  },
});
