// Cloudflare Pages middleware: serves the Markdown twin of a page (SCN-AGT-008). A request with Accept: text/markdown
// gets /guides/webhooks.md for /guides/webhooks/, and every .md answer has the type text/markdown.
interface Context {
  request: Request;
  next: () => Promise<Response>;
  env: { ASSETS: { fetch: (req: Request | URL) => Promise<Response> } };
}

export function twinPath(path: string): string | undefined {
  if (path.endsWith(".md")) return path;
  if (/\.[a-z0-9]+$/i.test(path)) return undefined;
  const trimmed = path.replace(/\/+$/, "");
  return (trimmed === "" ? "/index" : trimmed) + ".md";
}

function markdown(res: Response): Response {
  const out = new Response(res.body, res);
  out.headers.set("Content-Type", "text/markdown; charset=utf-8");
  out.headers.set("Vary", "Accept");
  return out;
}

export async function onRequest({ request, next, env }: Context): Promise<Response> {
  const url = new URL(request.url);
  if (url.pathname.endsWith(".md")) {
    const res = await next();
    return res.ok ? markdown(res) : res;
  }
  const wantsMarkdown = (request.headers.get("Accept") ?? "").includes("text/markdown");
  const twin = wantsMarkdown ? twinPath(url.pathname) : undefined;
  if (!twin) return next();
  const res = await env.ASSETS.fetch(new URL(twin, url));
  return res.ok ? markdown(res) : next();
}
