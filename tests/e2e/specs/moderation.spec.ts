// Moderation in the dashboard: the review queue (SCN-MOD-001) and the moderator who is also a member of a policy
// channel (SCN-MOD-006, SI-11).
import { expect, test, type Page } from "@playwright/test";
import { cli, node1, psql, server, state, unique, userToken } from "../lib/stack";

test.describe.configure({ mode: "serial" });

const run = unique("mod");
const mia = { email: `mia-${run}@example.com`, password: "mia e2e password 1", id: `${run}-mia` };
const ben = { id: `${run}-ben`, name: "Ben Hart" };
const ana = { id: `${run}-ana`, name: "Cnry7f3a Ana Quill" };
const rae = { id: `${run}-rae`, name: "Cnry91c2 Rae Voss" };
const eve = { id: `${run}-eve`, name: "Eve Lund" };
const reviewType = `rv${Date.now().toString(36)}`;
const reviewCid = `${reviewType}:m1`;

async function asUser(userId: string, method: string, path: string, body?: unknown): Promise<{ status: number; json: any }> {
  const acme = state().acme;
  const res = await fetch(node1 + path, {
    method,
    headers: { "Parley-Api-Key": acme.api_key, Authorization: "Bearer " + userToken(acme, userId), "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  return { status: res.status, json: text ? JSON.parse(text) : undefined };
}

async function signInMia(page: Page): Promise<void> {
  await page.goto(node1 + "/");
  await page.getByLabel("Email").fill(mia.email);
  await page.getByLabel("Password").fill(mia.password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
}

test.beforeAll(async () => {
  const acme = state().acme;
  await server(acme, "POST", "/v1/users", {
    users: [ben, ana, rae, eve, { id: mia.id, name: "Mia Stone" }].map(({ id, name }) => ({ id, name })),
  });
  cli(["admin", "create-user", mia.email, "--instance-admin=false"], mia.password + "\n");
  cli(["admin", "grant", mia.email, "app_moderator", "--app", acme.id]);
});

test("SCN-MOD-001 a flagged message is in the queue; the moderator deletes it from the dashboard; the flag is actioned and audited", async ({
  page,
}) => {
  const acme = state().acme;
  await server(acme, "POST", "/v1/channels", { type: "messaging", id: run, members: [{ user_id: ben.id }, { user_id: ana.id }] });
  const text = `Buy cheap watches ${run}`;
  const msg = await server<{ id: string }>(acme, "POST", `/v1/channels/messaging/${run}/messages`, { user_id: ana.id, text });
  const flagged = await asUser(ben.id, "POST", "/v1/flags", { message_id: msg.id, reason: "spam" });
  expect(flagged.status).toBe(201);

  await signInMia(page);
  await page.goto(`${node1}/apps/${acme.id}/moderation`);
  const queue = page.getByRole("table", { name: "Review queue" });
  const row = queue.getByRole("row").filter({ hasText: text });
  await expect(row).toBeVisible();
  await expect(row).toContainText(ben.name);
  await expect(row).toContainText("spam");
  await row.getByRole("button", { name: "Delete message" }).click();
  await expect(page.getByText("Message deleted.")).toBeVisible();
  await expect(queue.getByRole("row").filter({ hasText: text })).toHaveCount(0);

  await page.getByLabel("Show").selectOption("actioned");
  const done = page.getByRole("table", { name: "Review queue" }).getByRole("row").filter({ hasText: ben.name }).filter({ hasText: "spam" });
  await expect(done.first()).toContainText("actioned");
  await expect(done.first()).toContainText("delete_message");

  const deleted = await server<{ type: string }>(acme, "GET", `/v1/messages/${msg.id}`);
  expect(deleted.type).toBe("deleted");
  const rows = await psql(
    `SELECT actor_kind || ' ' || actor_id FROM parley.audit_log WHERE app_id = '${acme.id}' AND action = 'moderation.delete_message' AND target = 'flag:${flagged.json.id}'`,
  );
  expect(rows).toBe(`dashboard ${mia.email}`);
});

test("SCN-MOD-006 a channel moderator who is the editor sees the editor view, cannot change roles, and the dashboard full view is audited", async ({
  page,
}) => {
  const acme = state().acme;
  const tpl = await server<{ id: string }>(acme, "POST", "/v1/policy-templates", {
    name: `double ${run}`,
    preset: "peer_review_double_blind",
  });
  await server(acme, "POST", "/v1/channel-types", { name: reviewType, policy_template_id: tpl.id });
  await server(acme, "POST", "/v1/channels", {
    type: reviewType,
    id: "m1",
    members: [
      { user_id: ana.id, party: "author" },
      { user_id: rae.id, party: "reviewer" },
      { user_id: eve.id, party: "editor" },
      { user_id: mia.id, party: "editor", channel_role: "moderator" },
    ],
  });
  await server(acme, "POST", `/v1/channels/${reviewType}/m1/messages`, { user_id: rae.id, text: "Point 2 is answered." });
  await server(acme, "POST", `/v1/channels/${reviewType}/m1/messages`, { user_id: ana.id, text: "Thank you." });

  // The moderator's client gets exactly what the other editor's client gets: the role adds no disclosure.
  type Msg = { id: string; user: { id: string }; text: string };
  const history = async (userId: string) => {
    const r = await asUser(userId, "GET", `/v1/channels/${reviewType}/m1/messages`);
    expect(r.status).toBe(200);
    return (r.json.items as { message?: Msg }[]).flatMap((i) => (i.message ? [i.message] : []));
  };
  const people = (list: Msg[]) => list.map((m) => [m.user, m.text]);
  const asMia = await history(mia.id);
  const asEve = await history(eve.id);
  expect(asMia.length).toBe(2);
  expect(people(asMia)).toEqual(people(asEve));
  // Each viewer's own row carries no presence, so the rows of the two viewers are left out.
  const members = (r: { json: { members: { user: { id: string }; party?: string }[] } }) =>
    r.json.members.filter((m) => m.user.id !== mia.id && m.user.id !== eve.id).map((m) => [m.user, m.party]);
  expect(members(await asUser(mia.id, "GET", `/v1/channels/${reviewType}/m1/members`))).toEqual(
    members(await asUser(eve.id, "GET", `/v1/channels/${reviewType}/m1/members`)),
  );

  // A user token cannot change a channel role, not even a moderator's.
  const ref = asMia.find((m) => m.text === "Thank you.")!.user.id;
  const change = await asUser(mia.id, "PATCH", `/v1/channels/${reviewType}/m1/members/${encodeURIComponent(ref)}`, {
    channel_role: "moderator",
  });
  expect(change.status).toBe(403);

  // In the dashboard the moderator sees the reporter and the author at full, and the read is audited.
  const target = asMia.find((m) => m.text === "Point 2 is answered.")!;
  expect((await asUser(ana.id, "POST", "/v1/flags", { message_id: target.id, reason: "rude" })).status).toBe(201);
  const before = Number(
    await psql(
      `SELECT count(*) FROM parley.audit_log WHERE app_id = '${acme.id}' AND action = 'moderation.policy_view' AND target = '${reviewCid}'`,
    ),
  );
  await signInMia(page);
  await page.goto(`${node1}/apps/${acme.id}/moderation`);
  const row = page.getByRole("table", { name: "Review queue" }).getByRole("row").filter({ hasText: "Point 2 is answered." });
  await expect(row).toContainText(`${rae.name} (${rae.id})`);
  await expect(row).toContainText(`${ana.name} (${ana.id})`);
  await expect
    .poll(async () =>
      Number(
        await psql(
          `SELECT count(*) FROM parley.audit_log WHERE app_id = '${acme.id}' AND action = 'moderation.policy_view' AND target = '${reviewCid}' AND actor_id = '${mia.email}'`,
        ),
      ),
    )
    .toBeGreaterThan(before);
});
