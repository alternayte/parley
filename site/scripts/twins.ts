// Writes the Markdown twin of every docs page next to its HTML (/guides/webhooks/ → /guides/webhooks.md), and
// llms.txt and llms-full.txt at the site root (SCN-AGT-008). Runs after astro build. It fails when a built page has no
// source page, so a page cannot ship without its twin.
import { existsSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";

const site = join(import.meta.dir, "..");
const docs = join(site, "src", "content", "docs");
const dist = join(site, "dist");
const origin = (readFileSync(join(site, "astro.config.mjs"), "utf8").match(/site:\s*"([^"]+)"/) ?? [])[1];
if (!origin) throw new Error("astro.config.mjs has no site URL");

// The sections of llms.txt, in the order of the sidebar.
const sections: [string, (slug: string) => boolean][] = [
  ["Start", (s) => s === "index" || s.startsWith("quickstart/")],
  ["Guides", (s) => s.startsWith("guides/")],
  ["Examples", (s) => s.startsWith("examples/")],
  ["Reference", (s) => s.startsWith("reference/")],
];

interface Page {
  slug: string;
  title: string;
  description: string;
  order: number;
  body: string;
}

function walk(dir: string, ext: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return walk(path, ext);
    return path.endsWith(ext) ? [path] : [];
  });
}

function parse(path: string): Page {
  const text = readFileSync(path, "utf8");
  const m = text.match(/^---\n([\s\S]*?)\n---\n/);
  if (!m) throw new Error(`${path} has no front matter`);
  const field = (name: string) => (m[1]!.match(new RegExp(`^${name}:\\s*(.*)$`, "m")) ?? [])[1]?.trim() ?? "";
  const order = path.endsWith("/docs/index.md") ? 0 : Number((m[1]!.match(/^\s+order:\s*(\d+)/m) ?? [])[1] ?? 1000);
  const slug = relative(docs, path).replace(/\.mdx?$/, "");
  // Links between pages point at the twins, so an agent stays in Markdown.
  const body = text
    .slice(m[0].length)
    .replace(/\]\((\/[^)\s#]*?)\/(#[^)\s]*)?\)/g, (_, p: string, hash = "") => `](${p === "" ? "/index" : p}.md${hash})`)
    .replace(/<!--[\s\S]*?-->\n?/g, "")
    .trim();
  return { slug, title: field("title"), description: field("description"), order, body };
}

const pages = walk(docs, ".md")
  .map(parse)
  .sort((a, b) => a.order - b.order || a.slug.localeCompare(b.slug));
const url = (p: Page) => `${origin}/${p.slug}.md`;

for (const p of pages) {
  const html = join(dist, p.slug === "index" ? "index.html" : join(p.slug, "index.html"));
  if (!existsSync(html)) throw new Error(`${p.slug}: no built page at ${relative(site, html)}`);
  writeFileSync(join(dist, `${p.slug}.md`), `# ${p.title}\n\n> ${p.description}\n\n${p.body}\n`);
}
const built = walk(dist, "index.html").map((f) => relative(dist, f).replace(/\/?index\.html$/, "") || "index");
const missing = built.filter((slug) => !pages.some((p) => p.slug === slug));
if (missing.length) throw new Error(`built pages without a Markdown source: ${missing.join(", ")}`);

const index = pages.find((p) => p.slug === "index")!;
let llms = `# Parley\n\n> ${index.description}\n\nEvery page is also served as Markdown: add .md to its path, or send Accept: text/markdown.\n`;
for (const [name, match] of sections) {
  llms += `\n## ${name}\n\n`;
  for (const p of pages.filter((p) => match(p.slug))) llms += `- [${p.title}](${url(p)}): ${p.description}\n`;
}
const listed = sections.reduce((n, [, match]) => n + pages.filter((p) => match(p.slug)).length, 0);
if (listed !== pages.length) throw new Error("a page is in no section of llms.txt");
writeFileSync(join(dist, "llms.txt"), llms);
writeFileSync(
  join(dist, "llms-full.txt"),
  pages.map((p) => `# ${p.title}\n\nSource: ${url(p)}\n\n> ${p.description}\n\n${p.body}\n`).join("\n---\n\n"),
);
console.log(`twins: ${pages.length} Markdown pages, llms.txt and llms-full.txt`);
