import { expect, test } from "@playwright/test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { authed } from "../lib/socket";
import { compose, node1, people, root, state } from "../lib/stack";

type Doc = { paths: Record<string, Record<string, { tags?: string[] }>> };

/** The operations of a document; enterprise selects the operations with the Enterprise tag, or all others. */
const ops = (doc: Doc, enterprise = false) =>
  Object.entries(doc.paths)
    .flatMap(([p, item]) =>
      Object.entries(item)
        .filter(([, op]) => (op.tags ?? []).includes("Enterprise") === enterprise)
        .map(([m]) => `${m.toUpperCase()} ${p}`),
    )
    .sort();

test("SCN-CORE-001 one image serves the dashboard, the API document and the socket", async () => {
  const page = await fetch(node1 + "/");
  expect(page.status).toBe(200);
  expect(page.headers.get("content-type")).toContain("text/html");
  expect(await page.text()).toContain('<div id="root">');

  const live = await (await fetch(node1 + "/v1/openapi.json")).json();
  const repo = JSON.parse(readFileSync(join(root, "api/openapi.json"), "utf8"));
  // The repository document is the Enterprise build's (D-223); the community image serves the rest exactly.
  expect(ops(live)).toEqual(ops(repo));
  expect(ops(live).length).toBeGreaterThan(40);
  expect(ops(live, true)).toEqual([]);
  expect(ops(repo, true).length).toBeGreaterThan(0);

  const s = await authed(state().acme, people.ana.id);
  s.close();

  const config = JSON.parse(compose(["config", "--format", "json"])) as {
    services: Record<string, { ports?: { target: number; published?: string }[] }>;
  };
  for (const [name, svc] of Object.entries(config.services)) {
    for (const p of svc.ports ?? []) expect(p.target, `service ${name} publishes port ${p.target}`).not.toBe(8081);
  }
});
