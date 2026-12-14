import { expect, test } from "@playwright/test";
import { client } from "../lib/socket";
import { exampleOrigin, server, state, unique, useExample } from "../lib/stack";
import { signIn } from "../lib/widget";

test.beforeAll(async () => {
  await useExample("plain");
});

test("SCN-NTF-001 a server call notifies 3 users; group_key replaces; read, read-all and delete change the inbox", async ({ browser }) => {
  const { acme } = state();
  const id = unique("ntf");
  const users = ["ana", "ben", "rae"].map((n) => ({ id: `${id}-${n}`, name: `${n} ${id}` }));
  await server(acme, "POST", "/v1/users", { users });
  const page = await (await browser.newContext()).newPage();
  await signIn(page, exampleOrigin, users[0]!.id, users[0]!.name);
  const ben = await client(acme, users[1]!.id);
  const rae = await client(acme, users[2]!.id);
  const news: string[] = [];
  for (const c of [ben, rae])
    c.on("notification.new", (e) => news.push(String((e as { notification?: { title?: string } }).notification?.title)));

  await server(acme, "POST", "/v1/notifications", {
    user_ids: users.map((u) => u.id),
    category: "billing",
    title: "Invoice 1",
    body: "Your invoice is ready",
    group_key: "invoice",
  });
  await expect.poll(() => news.length).toBe(2);
  expect(news).toEqual(["Invoice 1", "Invoice 1"]);
  expect(ben.store.snapshot().notifications.unseen).toBe(1);

  // ana's widget: the Notifications tab shows the badge, the list shows the notification, opening the list marks it seen.
  const inbox = page.locator("parley-inbox");
  const tab = inbox.getByRole("tab", { name: /Notifications/ });
  await expect(tab.locator(".pl-badge")).toHaveText("1");
  await tab.click();
  const row = inbox.locator(".pl-ntf-row", { hasText: "Invoice 1" });
  await expect(row).toBeVisible();
  await expect(tab.locator(".pl-badge")).toHaveCount(0);

  // A second notification with the same group key replaces the unread one.
  await server(acme, "POST", "/v1/notifications", {
    user_ids: [users[0]!.id],
    category: "billing",
    title: "Invoice 2",
    group_key: "invoice",
  });
  await expect(inbox.locator(".pl-ntf-row", { hasText: "Invoice 2" })).toBeVisible();
  await expect(row).toHaveCount(0);

  // Read one in the widget, then read-all and delete through the client.
  await inbox.locator(".pl-ntf-row", { hasText: "Invoice 2" }).locator(".pl-ntf-item").click();
  await expect(inbox.locator(".pl-ntf-row", { hasText: "Invoice 2" })).toHaveAttribute("data-read", "true");
  await server(acme, "POST", "/v1/notifications", { user_ids: [users[1]!.id], category: "news", title: "News" });
  await expect.poll(() => ben.store.snapshot().notifications.unread).toBe(2);
  await ben.markNotificationsRead("all");
  expect(ben.store.snapshot().notifications.unread).toBe(0);
  await ben.loadNotifications();
  const first = ben.store.snapshot().notifications.items[0]!;
  await ben.deleteNotification(first.id);
  expect(ben.store.snapshot().notifications.items.map((n) => n.id)).not.toContain(first.id);
  const inboxAfter = await rae.loadNotifications();
  expect(inboxAfter.map((n) => n.title)).toEqual(["Invoice 1"]);
  expect(rae.store.snapshot().notifications.unread).toBe(1);
  await inbox.getByRole("button", { name: "Remove the notification Invoice 2" }).click();
  await expect(inbox.locator(".pl-ntf-row")).toHaveCount(0);
  ben.disconnect();
  rae.disconnect();
  await page.context().close();
});
