import { expect, test } from "@playwright/test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { authed, RawSocket } from "../lib/socket";
import { examples, exampleOrigin, node1, people, root, server, startExample, state, unique, userToken } from "../lib/stack";
import { chatThroughWidget, signIn as signInAt } from "../lib/widget";

let stop: () => void;

test.describe.configure({ mode: "serial" });

test.beforeAll(async () => {
  stop = await startExample("plain");
});

test.afterAll(() => stop?.());

const signIn = (page: import("@playwright/test").Page, userId: string, name: string) => signInAt(page, exampleOrigin, userId, name);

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
  const anaInbox = anaPage.locator("parley-inbox");
  for (const text of payloads) {
    await anaInbox.getByPlaceholder("Write a message").fill(text);
    await anaInbox.getByRole("button", { name: "Send" }).click();
    await expect(anaInbox.locator(".pl-m", { hasText: text })).not.toContainText("Sending");
  }
  await benPage.locator("parley-inbox .pl-item").first().click();
  const list = benPage.locator("parley-inbox .pl-msgs");
  for (const text of payloads) await expect(list.getByText(text, { exact: true })).toBeVisible();
  // The widget makes links of http and https URLs only: no element here comes from the message text.
  await expect(list.locator("img, a, script, iframe")).toHaveCount(0);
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

test("SCN-UX-002 the plain HTML example mounts the widget; users send, receive, react, thread and upload", async ({ browser }) => {
  await chatThroughWidget(browser, examples.plain.origin);
});

test("SCN-UX-003 the widget keeps its theme in a host page with its own styles, and switches to French", async ({ page }) => {
  const { acme } = state();
  const id = unique("ux3");
  await server(acme, "POST", "/v1/users", {
    users: [
      { id: `${id}-ana`, name: "Ana" },
      { id: `${id}-ben`, name: "Ben" },
    ],
  });
  await server(acme, "POST", "/v1/channels", { type: "messaging", id, members: [{ user_id: `${id}-ana` }, { user_id: `${id}-ben` }] });
  await server(acme, "POST", `/v1/channels/messaging/${id}/messages`, { user_id: `${id}-ben`, text: "bonjour" });
  await server(acme, "POST", `/v1/channels/messaging/${id}/messages`, { user_id: `${id}-ana`, text: "salut" });

  const q = new URLSearchParams({ user: `${id}-ana`, name: "Ana", server: node1, cid: `messaging:${id}` });
  await page.goto(`${exampleOrigin}/host.html?${q}`);
  const widget = page.locator("parley-channel");
  await expect(widget.locator(".pl-m", { hasText: "bonjour" })).toBeVisible();
  await widget.getByPlaceholder("Write a message").fill("x");

  const style = (sel: string, prop: string) =>
    page
      .locator(sel)
      .first()
      .evaluate((el, p) => getComputedStyle(el).getPropertyValue(p), prop);
  expect(await style("#host-button", "color")).toBe("rgb(255, 0, 0)");
  expect(await style("parley-channel .pl-btn", "color")).toBe("rgb(255, 255, 255)");
  expect(await style("parley-channel .pl-btn", "background-color")).toBe("rgb(47, 93, 138)");
  expect(await style("parley-channel .pl-m-tools button", "color")).toBe("rgb(95, 104, 115)");
  expect(await style("parley-channel .pl-root", "font-family")).toContain("system-ui");
  expect(await style("parley-channel .pl-head h2", "font-size")).toBe("15px");

  await page.getByRole("button", { name: "Français" }).click();
  await expect(widget.getByPlaceholder("Écrire un message")).toBeVisible();
  const en = JSON.parse(readFileSync(join(root, "sdk/widget/locales/en.json"), "utf8")) as Record<string, string>;
  const fr = JSON.parse(readFileSync(join(root, "sdk/widget/locales/fr.json"), "utf8")) as Record<string, string>;
  const shown = await widget.evaluate((el) => {
    const parts = [(el as HTMLElement).innerText];
    for (const n of el.querySelectorAll("*")) {
      for (const a of ["aria-label", "placeholder", "title"]) {
        const v = n.getAttribute(a);
        if (v) parts.push(v);
      }
    }
    return parts.join("\n");
  });
  const english = Object.entries(en)
    .filter(([k, v]) => v !== fr[k] && !v.includes("{"))
    .map(([, v]) => v)
    .filter((v) => shown.includes(v));
  expect(english).toEqual([]);
  expect(shown).toContain("Envoyer");
});
