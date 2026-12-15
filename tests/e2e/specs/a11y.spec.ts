// SCN-UX-007: every dashboard page and every widget view has no axe-core violation of WCAG 2.2 A and AA, and the
// main paths work with the keyboard only.
import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { cli, examples, node1, server, state, unique, type AppState } from "../lib/stack";
import { signIn as widgetSignIn } from "../lib/widget";

const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22a", "wcag22aa"];

/** Fails with each violation and the elements that have it. include limits the check to one part of the page. */
async function axe(page: Page, label: string, include?: string): Promise<void> {
  let b = new AxeBuilder({ page }).withTags(tags);
  if (include) b = b.include(include);
  const r = await b.analyze();
  const found = r.violations.map((v) => `${v.id} (${v.impact}): ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`);
  expect(found, `${label}: axe-core violations`).toEqual([]);
}

async function useSession(page: Page): Promise<void> {
  const host = new URL(node1).hostname;
  await page.context().addCookies(
    state()
      .operator.cookie.split("; ")
      .map((c) => {
        const i = c.indexOf("=");
        return { name: c.slice(0, i), value: c.slice(i + 1), domain: host, path: "/" };
      }),
  );
}

/** Opens a dashboard page and waits until it has loaded. */
async function open(page: Page, path: string): Promise<void> {
  await page.goto(node1 + path);
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
  await expect(page.locator("main h1").first()).toBeVisible();
  await expect(page.getByText("Loading")).toHaveCount(0);
}

test("SCN-UX-007 every dashboard page passes axe-core", async ({ page }) => {
  await page.goto(node1 + "/");
  await expect(page.getByLabel("Email")).toBeVisible();
  await axe(page, "sign-in");
  for (const path of ["/setup?token=not-a-token", "/reset-password?token=not-a-token"]) {
    await page.goto(node1 + path);
    await expect(page.locator("h1").first()).toBeVisible();
    await axe(page, path);
  }

  await useSession(page);
  const acme: AppState = state().acme;
  const tpl = await server<{ id: string }>(acme, "POST", "/v1/policy-templates", {
    name: unique("a11y"),
    preset: "peer_review_double_blind",
  });
  const app = `/apps/${acme.id}`;
  const pages = ["/", "/tokens", "/instance", "/account", "/device", app, `${app}/policies`, `${app}/policies/${tpl.id}`];
  for (const s of ["channels", "moderation", "users", "audit", "usage", "webhooks", "hooks", "notify"]) pages.push(`${app}/${s}`);
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    for (const path of pages) {
      await open(page, path);
      await axe(page, `${path} (${scheme})`);
    }
  }
  await page.keyboard.press("ControlOrMeta+k");
  await expect(page.getByRole("combobox", { name: "Page or app" })).toBeFocused();
  await axe(page, "command palette");
});

test("SCN-UX-007 the dashboard works with the keyboard only", async ({ page }) => {
  const email = `${unique("keys")}@example.com`;
  const password = "keyboard only password 1";
  cli(["admin", "create-user", email, "--instance-admin=false"], password + "\n");
  const acme: AppState = state().acme;
  cli(["admin", "grant", email, "app_admin", "--app", acme.id]);

  // Sign in: the email field is the first stop of the Tab order.
  await page.goto(node1 + "/");
  await page.keyboard.press("Tab");
  await expect(page.getByLabel("Email")).toBeFocused();
  await page.keyboard.type(email);
  await page.keyboard.press("Tab");
  await expect(page.getByLabel("Password")).toBeFocused();
  await page.keyboard.type(password);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();

  // The command palette opens a page of the app; the focus moves to the page.
  await page.keyboard.press("ControlOrMeta+k");
  const box = page.getByRole("combobox", { name: "Page or app" });
  await expect(box).toBeFocused();
  await page.keyboard.type("acme webhooks");
  await expect(page.getByRole("listbox", { name: "Page or app" }).getByRole("option", { selected: true })).toHaveText("acme: Webhooks");
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(`${node1}/apps/${acme.id}/webhooks`);
  await expect(page.locator("main")).toBeFocused();

  // Arrow keys choose an entry; Escape closes the palette without a change.
  await page.keyboard.press("ControlOrMeta+k");
  await page.keyboard.type("acme");
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("listbox", { name: "Page or app" }).getByRole("option", { selected: true })).toHaveText(
    "acme: Policy templates",
  );
  await page.keyboard.press("Escape");
  await expect(box).toBeHidden();
  await expect(page).toHaveURL(`${node1}/apps/${acme.id}/webhooks`);

  // The side navigation of the app is reachable with Tab, and Enter follows a link.
  const usage = page.getByRole("link", { name: "Usage" });
  for (let i = 0; i < 40 && !(await usage.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab");
  await expect(usage).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(`${node1}/apps/${acme.id}/usage`);
});

test("SCN-UX-007 every widget view passes axe-core and works with the keyboard only", async ({ browser }) => {
  const id = unique("a11y");
  const ana = { id: `${id}-ana`, name: "Ana Keys" };
  const ben = { id: `${id}-ben`, name: "Ben Keys" };
  const benPage = await (await browser.newContext()).newPage();
  await widgetSignIn(benPage, examples.plain.origin, ben.id, ben.name);
  const page = await (await browser.newContext()).newPage();
  await widgetSignIn(page, examples.plain.origin, ana.id, ana.name);
  const inbox = page.locator("parley-inbox");
  await axe(page, "inbox, empty", "parley-inbox");

  // Keyboard only: open a 1:1, write and send, then open the thread of the message.
  await page.getByPlaceholder("User ID for a 1:1").focus();
  await page.keyboard.type(ben.id);
  await page.keyboard.press("Enter");
  await expect(inbox.locator(".pl-main h2")).toHaveText(ben.name);
  const composer = inbox.locator(".pl-main").getByPlaceholder("Write a message");
  for (let i = 0; i < 40 && !(await composer.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab");
  await expect(composer).toBeFocused();
  await page.keyboard.type("sent with the keyboard");
  await page.keyboard.press("Enter");
  const msg = inbox.locator(".pl-main .pl-m", { hasText: "sent with the keyboard" });
  await expect(msg).toBeVisible();
  await expect(composer).toBeFocused();
  await axe(page, "inbox with a channel", "parley-inbox");

  const reply = msg.getByRole("button", { name: "Reply in thread" });
  for (let i = 0; i < 60 && !(await reply.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Shift+Tab");
  await expect(reply).toBeFocused();
  await page.keyboard.press("Enter");
  const thread = inbox.locator(".pl-thread");
  await expect(thread).toBeVisible();
  await axe(page, "thread", "parley-inbox");
  await thread.getByPlaceholder("Write a message").focus();
  await page.keyboard.type("a reply with the keyboard");
  await page.keyboard.press("Enter");
  await expect(thread.locator(".pl-m", { hasText: "a reply with the keyboard" })).toBeVisible();

  const react = msg.getByRole("button", { name: "Add a reaction" });
  await react.focus();
  await page.keyboard.press("Enter");
  await expect(msg.getByRole("button", { name: "like" })).toBeVisible();
  await axe(page, "reaction picker", "parley-inbox");
  await page.keyboard.press("Escape");

  await page.getByRole("button", { name: "Channel" }).click();
  await expect(page.locator("parley-channel .pl-m", { hasText: "sent with the keyboard" })).toBeVisible();
  await axe(page, "channel", "parley-channel");

  // The launcher and the notifications list are not on the example page; add them after Parley.init.
  await server(state().acme, "POST", "/v1/notifications", { user_ids: [ana.id], category: "orders", title: "Your order shipped" });
  await page.evaluate(() => {
    for (const name of ["parley-launcher", "parley-notifications"]) document.body.append(document.createElement(name));
  });
  await expect(page.locator("parley-launcher button").first()).toBeVisible();
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await axe(page, `launcher (${scheme})`, "parley-launcher");
    await axe(page, `notifications (${scheme})`, "parley-notifications");
    await axe(page, `channel (${scheme})`, "parley-channel");
  }
  await page.context().close();
  await benPage.context().close();
});
