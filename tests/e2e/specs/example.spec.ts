import { expect, test, type Page } from "@playwright/test";
import { spawn, type ChildProcess } from "node:child_process";
import { join } from "node:path";
import { authed, RawSocket } from "../lib/socket";
import { exampleOrigin, node1, node2, people, root, server, state, unique, userToken } from "../lib/stack";

let example: ChildProcess;

test.describe.configure({ mode: "serial" });

test.beforeAll(async () => {
  const { acme } = state();
  example = spawn("bun", ["serve.ts"], {
    cwd: join(root, "examples/plain-html"),
    env: { ...process.env, PARLEY_URLS: `${node1},${node2}`, PARLEY_API_KEY: acme.api_key, PARLEY_APP_SECRET: acme.secret, PORT: "5173" },
    stdio: "ignore",
  });
  const end = Date.now() + 15_000;
  for (;;) {
    try {
      if ((await fetch(exampleOrigin + "/servers")).ok) break;
    } catch {
      // not listening yet
    }
    if (Date.now() > end) throw new Error("the example server did not start");
    await new Promise((r) => setTimeout(r, 200));
  }
});

test.afterAll(() => {
  example?.kill();
});

async function signIn(page: Page, userId: string, name: string, node = node1): Promise<void> {
  await page.goto(exampleOrigin);
  await page.locator("#server").selectOption(node);
  await page.getByLabel("User ID").fill(userId);
  await page.getByLabel("Display name").fill(name);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.locator("#app")).toBeVisible();
  await expect(page.locator("#state")).toHaveText("");
}

test("SCN-APP-009 only allowed origins connect from a browser; server calls need no origin", async ({ page }) => {
  const { acme } = state();
  const sockets: string[] = [];
  page.on("websocket", (ws) => sockets.push(ws.url()));
  await signIn(page, people.ana.id, people.ana.name);
  expect(sockets).toEqual([node1.replace("http", "ws") + "/v1/connect"]);

  const evil = new RawSocket(node1, "http://evil.localhost");
  await evil.send({ type: "auth", api_key: acme.api_key, token: userToken(acme, people.ana.id) });
  expect(await evil.closed).toBe(4003);
  const cors = await fetch(node1 + "/v1/me", {
    headers: { Origin: "http://evil.localhost", "Parley-Api-Key": acme.api_key, Authorization: "Bearer " + userToken(acme, people.ana.id) },
  });
  expect(cors.status).toBe(403);
  expect(cors.headers.get("access-control-allow-origin")).toBeNull();

  const noOrigin = await authed(acme, people.ana.id);
  noOrigin.close();
  await server(acme, "GET", `/v1/users/${people.ana.id}`);
});

test("SCN-SEC-003 markup and javascript links in messages stay inert text", async ({ browser }) => {
  const id = unique("xss");
  const a = { id: `${id}-ana`, name: "Ana" };
  const b = { id: `${id}-ben`, name: "Ben" };
  const payloads = ["<img src=x onerror=alert(1)>", "[open](javascript:alert(1)) javascript:alert(2)"];

  const anaPage = await (await browser.newContext()).newPage();
  const benPage = await (await browser.newContext()).newPage();
  const dialogs: string[] = [];
  const html: string[] = [];
  for (const p of [anaPage, benPage]) {
    p.on("dialog", (d) => {
      dialogs.push(d.message());
      void d.dismiss();
    });
    p.on("response", async (res) => {
      if (!res.url().startsWith(node1)) return;
      const type = res.headers()["content-type"] ?? "";
      const body = await res.text().catch(() => "");
      if (body.includes("<img") && !type.startsWith("application/json")) html.push(`${res.url()} ${type}`);
    });
  }
  await signIn(benPage, b.id, b.name);
  await signIn(anaPage, a.id, a.name);
  await anaPage.getByPlaceholder("User ID for a 1:1").fill(b.id);
  await anaPage.getByRole("button", { name: "Open 1:1" }).click();
  for (const text of payloads) {
    await anaPage.getByPlaceholder("Write a message").fill(text);
    await anaPage.getByRole("button", { name: "Send" }).click();
  }
  await benPage.locator("#channels button").first().click();
  const list = benPage.locator("#messages");
  for (const text of payloads) await expect(list.getByText(text, { exact: true })).toBeVisible();
  await expect(list.locator("img, a, script")).toHaveCount(0);
  await benPage.waitForTimeout(500);
  expect(dialogs).toEqual([]);
  expect(html).toEqual([]);

  const { acme } = state();
  const headers = { "Parley-Api-Key": acme.api_key, Authorization: "Bearer " + userToken(acme, b.id) };
  const page = (await (await fetch(`${node1}/v1/channels`, { headers })).json()) as { channels: { channel: { cid: string } }[] };
  const [type, cidID] = page.channels[0].channel.cid.split(":");
  const res = await fetch(`${node1}/v1/channels/${type}/${cidID}/messages`, { headers });
  expect(res.headers.get("content-type")).toContain("application/json");
  const items = ((await res.json()) as { items: { message?: { text: string } }[] }).items;
  expect(items.map((x) => x.message?.text).reverse()).toEqual(payloads);
});
