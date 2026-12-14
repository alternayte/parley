// Prepares the running Compose stack: two apps, the fixture users and the allowed origin of the example page.
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import { cli, examples, launchExample, node1, node2, people, server, statePath, useExample, type AppState, type State } from "./lib/stack";

async function ready(base: string): Promise<void> {
  const until = Date.now() + 180_000;
  let last = "";
  while (Date.now() < until) {
    try {
      const res = await fetch(base + "/readyz");
      if (res.ok) return;
      last = `${res.status} ${await res.text()}`;
    } catch (err) {
      last = String(err);
    }
    await new Promise((r) => setTimeout(r, 1000));
  }
  throw new Error(`${base} is not ready: ${last}`);
}

export default async function globalSetup(): Promise<void> {
  await Promise.all([ready(node1), ready(node2)]);
  const acme = JSON.parse(cli(["app", "create", "acme"])) as AppState;
  const other = JSON.parse(cli(["app", "create", "other"])) as AppState;

  const operator = { email: `operator-${Date.now().toString(36)}@example.com`, password: "e2e operator password 1" };
  cli(["admin", "create-user", operator.email], operator.password + "\n");
  const signIn = await fetch(node1 + "/auth/sign-in/email", {
    method: "POST",
    headers: { Origin: node1, "Content-Type": "application/json" },
    body: JSON.stringify({ email: operator.email, password: operator.password }),
  });
  if (!signIn.ok) throw new Error(`operator sign-in: ${signIn.status} ${await signIn.text()}`);
  const cookie = signIn.headers
    .getSetCookie()
    .map((c) => c.split(";")[0])
    .join("; ");
  const res = await fetch(`${node1}/v1/apps/${acme.id}/settings`, {
    method: "PATCH",
    headers: { Origin: node1, Cookie: cookie, "Content-Type": "application/json" },
    body: JSON.stringify({ allowed_origins: Object.values(examples).map((e) => e.origin) }),
  });
  if (!res.ok) throw new Error(`allowed origins: ${res.status} ${await res.text()}`);

  await server(acme, "POST", "/v1/users", { users: [people.ana, people.ben, people.rae] });
  await server(other, "POST", "/v1/users", { users: [people.mallory] });

  const s: State = { acme, other, operator: { ...operator, cookie }, examplePids: [] };
  mkdirSync(dirname(statePath), { recursive: true });
  writeFileSync(statePath, JSON.stringify(s, null, 2));
  // One server per example for the whole run: spec files in several workers share them.
  s.examplePids = (Object.keys(examples) as (keyof typeof examples)[]).map(launchExample);
  writeFileSync(statePath, JSON.stringify(s, null, 2));
  for (const name of Object.keys(examples) as (keyof typeof examples)[]) await useExample(name);
}
