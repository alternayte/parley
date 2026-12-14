// Drives the example apps and the widget inside them.
import { expect, type Browser, type Page } from "@playwright/test";
import { node1, unique } from "./stack";

export async function signIn(page: Page, origin: string, userId: string, name: string, node = node1): Promise<void> {
  await page.goto(origin);
  await page.locator("#server").selectOption(node);
  await page.getByLabel("User ID").fill(userId);
  await page.getByLabel("Display name").fill(name);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.locator("#app")).toBeVisible();
  await expect(page.locator("#state")).toHaveText("");
}

/**
 * SCN-UX-002 in one example: ana opens a 1:1 with ben; they send, receive, react, reply in a thread and share a
 * file through <parley-inbox>; then ana's <parley-channel> shows the same conversation.
 */
export async function chatThroughWidget(browser: Browser, origin: string): Promise<void> {
  const id = unique("ux2");
  const a = { id: `${id}-ana`, name: "Ana Ux" };
  const b = { id: `${id}-ben`, name: "Ben Ux" };
  const anaPage = await (await browser.newContext()).newPage();
  const benPage = await (await browser.newContext()).newPage();
  await signIn(benPage, origin, b.id, b.name);
  await signIn(anaPage, origin, a.id, a.name);

  await anaPage.getByPlaceholder("User ID for a 1:1").fill(b.id);
  await anaPage.getByRole("button", { name: "Open 1:1" }).click();
  const anaInbox = anaPage.locator("parley-inbox");
  await expect(anaInbox.locator(".pl-main h2")).toHaveText(b.name);
  await anaInbox.getByPlaceholder("Write a message").fill("hello from ana");
  await anaInbox.getByPlaceholder("Write a message").press("Enter");

  const benInbox = benPage.locator("parley-inbox");
  await benInbox.locator(".pl-item", { hasText: a.name }).click();
  const benMsg = benInbox.locator(".pl-main .pl-m", { hasText: "hello from ana" });
  await expect(benMsg).toBeVisible();

  await benMsg.getByRole("button", { name: "Add a reaction" }).click();
  await benMsg.getByRole("button", { name: "like" }).click();
  await expect(anaInbox.locator(".pl-main .pl-m", { hasText: "hello from ana" }).locator(".pl-react")).toHaveText("👍 1");

  await benMsg.getByRole("button", { name: "Reply in thread" }).click();
  const benThread = benInbox.locator(".pl-thread");
  await benThread.getByPlaceholder("Write a message").fill("a reply from ben");
  await benThread.getByPlaceholder("Write a message").press("Enter");
  const anaMsg = anaInbox.locator(".pl-main .pl-m", { hasText: "hello from ana" });
  await anaMsg.getByRole("button", { name: "1 reply" }).click();
  await expect(anaInbox.locator(".pl-thread .pl-m", { hasText: "a reply from ben" })).toBeVisible();
  await anaInbox.getByRole("button", { name: "Close thread" }).click();

  const content = `notes ${id}\n`;
  await anaInbox
    .locator(".pl-main input[type=file]")
    .setInputFiles({ name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from(content) });
  await expect(anaInbox.locator(".pl-main .pl-chip")).toHaveText(/^notes\.txt/);
  await anaInbox.locator(".pl-main").getByRole("button", { name: "Send" }).click();
  const file = benInbox.getByRole("button", { name: "Download notes.txt" });
  await expect(file).toBeVisible();
  const [download] = await Promise.all([benPage.waitForEvent("download"), file.click()]);
  expect(download.suggestedFilename()).toBe("notes.txt");
  const { readFile } = await import("node:fs/promises");
  expect(await readFile(await download.path(), "utf8")).toBe(content);

  await anaPage.getByRole("button", { name: "Channel" }).click();
  const anaChannel = anaPage.locator("parley-channel");
  await expect(anaChannel.locator(".pl-m", { hasText: "hello from ana" })).toBeVisible();
  await expect(anaChannel.getByRole("button", { name: "Download notes.txt" })).toBeVisible();
  await anaPage.context().close();
  await benPage.context().close();
}
