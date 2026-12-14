// Disclosure in the browser: the widget in a policy channel (SCN-DSC-018 and leak suite step 6), the policy editor
// (SCN-DSC-001) and view-as (SCN-DSC-014) in the dashboard.
import { expect, test, type Page } from "@playwright/test";
import { examples, node1, psql, server, startExample, state, unique, userToken } from "../lib/stack";
import { signIn as widgetSignIn } from "../lib/widget";

test.describe.configure({ mode: "serial" });

const run = unique("dsc");
const tplName = `double ${run}`;
const typeName = `rv${Date.now().toString(36)}`;
const cid = `${typeName}:m1`;
const people = {
  ana: { id: `${run}-ana`, name: "Cnry7f3a Ana Quill", party: "author" },
  rae: { id: `${run}-rae`, name: "Cnry91c2 Rae Voss", party: "reviewer" },
  rex: { id: `${run}-rex`, name: "Cnry4d0e Rex Doyle", party: "reviewer" },
  eve: { id: `${run}-eve`, name: "Eve Lund", party: "editor" },
};
/** Hosts whose loads the browser must never make because of a message (§9.6). */
const tracked = ["track.test", "docs.test"];

let stop: () => void = () => undefined;

test.beforeAll(async () => {
  const acme = state().acme;
  await server(acme, "POST", "/v1/users", { users: Object.values(people).map(({ id, name }) => ({ id, name })) });
  const tpl = await server<{ id: string }>(acme, "POST", "/v1/policy-templates", { name: tplName, preset: "peer_review_double_blind" });
  await server(acme, "POST", "/v1/channel-types", { name: typeName, policy_template_id: tpl.id });
  await server(acme, "POST", "/v1/channels", {
    type: typeName,
    id: "m1",
    name: "MS-2041 review",
    members: Object.values(people).map((p) => ({ user_id: p.id, party: p.party })),
  });
  await server(acme, "POST", `/v1/channels/${typeName}/m1/messages`, {
    user_id: people.rae.id,
    text: "Point 2 is answered. See https://docs.test/a and ![x](https://track.test/p.png)",
  });
  await server(acme, "POST", `/v1/channels/${typeName}/m1/messages`, {
    user_id: people.rex.id,
    text: "Only for the editor: table 2 does not match.",
    audience: ["editor"],
  });
  stop = await startExample("plain");
});

test.afterAll(() => stop());

function watchRemote(page: Page): string[] {
  const seen: string[] = [];
  page.on("request", (req) => {
    const host = new URL(req.url()).hostname;
    if (tracked.some((h) => host === h || host.endsWith("." + h))) seen.push(req.url());
  });
  return seen;
}

test("SCN-DSC-018 the widget in a policy channel shows aliases and loads no remote content", async ({ browser }) => {
  const page = await (await browser.newContext()).newPage();
  const remote = watchRemote(page);
  await widgetSignIn(page, examples.plain.origin, people.ana.id, people.ana.name);
  const inbox = page.locator("parley-inbox");
  await inbox.locator(".pl-item", { hasText: "MS-2041 review" }).click();
  const main = inbox.locator(".pl-main");
  await expect(main.locator(".pl-banner")).toContainText("You are Author 1.");
  await expect(main.locator(".pl-banner")).toContainText("Stage: review");
  const msg = main.locator(".pl-m", { hasText: "Point 2 is answered" });
  await expect(msg.locator(".pl-aliasname")).toHaveText(/^Reviewer \d$/);
  await expect(msg.locator(".pl-av-alias")).toBeVisible();
  // The Markdown image stays a link; the restricted message never reaches the author.
  await expect(msg.getByRole("link", { name: "https://track.test/p.png" })).toBeVisible();
  await expect(main).not.toContainText("table 2 does not match");
  const html = await page.content();
  for (const canary of ["Cnry91c2", "Cnry4d0e", people.rae.id, people.rex.id]) expect(html).not.toContain(canary);
  await page.waitForTimeout(1000);
  expect(remote, "requests from the browser to tracked hosts").toEqual([]);
});

async function signInDashboard(page: Page): Promise<void> {
  const op = state().operator;
  await page.goto(node1 + "/");
  await page.getByLabel("Email").fill(op.email);
  await page.getByLabel("Password").fill(op.password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
}

test("SCN-DSC-001 a template made through the API appears in the dashboard editor with live validation", async ({ page }) => {
  await signInDashboard(page);
  await page.goto(`${node1}/apps/${state().acme.id}/policies`);
  await page.getByRole("link", { name: tplName }).click();
  await expect(page.getByRole("heading", { name: tplName })).toBeVisible();
  await expect(page.getByLabel("What Reviewer sees of Author in stage review")).toHaveValue("alias");
  await page.getByRole("button", { name: /2\. decided/ }).click();
  await page.getByLabel("What Reviewer sees of Author in stage decided").selectOption("hidden");
  await expect(page.getByRole("button", { name: /2\. decided · 1 problem/ })).toBeVisible();
  await expect(page.locator(".errtext")).toContainText("goes down from alias");
  await expect(page.getByRole("button", { name: "Save version 2" })).toBeDisabled();
});

test("SCN-DSC-014 view-as shows the JSON that the member's client gets and writes an audit row", async ({ page }) => {
  await signInDashboard(page);
  const before = Number(await psql(`SELECT count(*) FROM parley.audit_log WHERE action = 'channel.view_as' AND target = '${cid}'`));
  await page.goto(`${node1}/apps/${state().acme.id}/channels`);
  await page
    .getByRole("row", { name: new RegExp(cid) })
    .getByRole("button", { name: "Open" })
    .click();
  await page.getByLabel("Member").selectOption(people.ana.id);
  const history = page.waitForResponse(
    (r) => r.url().includes(`/messages?`) && r.url().includes(`as_user=${encodeURIComponent(people.ana.id)}`),
  );
  await page.getByRole("button", { name: "View as this member" }).click();
  const shown = (await (await history).json()) as Record<string, unknown>;
  await expect(page.locator(".preview")).toContainText("Seen as a member of Author");

  const own = await fetch(`${node1}/v1/channels/${typeName}/m1/messages?limit=50`, {
    headers: { Authorization: `Bearer ${userToken(state().acme, people.ana.id)}`, "Parley-Api-Key": state().acme.api_key },
  });
  expect(shown).toEqual((await own.json()) as Record<string, unknown>);
  const after = Number(await psql(`SELECT count(*) FROM parley.audit_log WHERE action = 'channel.view_as' AND target = '${cid}'`));
  expect(after).toBeGreaterThan(before);
});
