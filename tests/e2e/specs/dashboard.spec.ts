import { expect, test, type Page } from "@playwright/test";
import { cli, compose, node1, state, totp } from "../lib/stack";

test.describe.configure({ mode: "serial" });

/** Every call that the dashboard makes to the Parley origin, as "METHOD /path". */
const calls = new Set<string>();

function record(page: Page): void {
  page.on("request", (req) => {
    const u = new URL(req.url());
    if (u.origin !== node1) return;
    if (u.pathname.startsWith("/v1/") || u.pathname.startsWith("/auth/")) calls.add(`${req.method()} ${u.pathname}`);
  });
}

/** Waits until a new TOTP time step starts, so a code is never used twice. */
async function freshCode(secret: string, used: Set<string>): Promise<string> {
  for (;;) {
    const code = totp(secret);
    if (!used.has(code)) {
      used.add(code);
      return code;
    }
    await new Promise((r) => setTimeout(r, 1000));
  }
}

async function signIn(page: Page, email: string, password: string): Promise<void> {
  await page.goto(node1 + "/");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
}

async function enrolTOTP(page: Page, used: Set<string>): Promise<string> {
  await page.getByRole("link", { name: "Account" }).click();
  await page.getByRole("button", { name: "Turn on two-step sign-in" }).click();
  const secret = (await page.getByTestId("totp-secret").textContent())!.trim();
  await page.getByLabel("Code from your authenticator app").fill(await freshCode(secret, used));
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByText("Two-step sign-in is on.")).toBeVisible();
  await expect(page.locator("ul.codes li")).not.toHaveCount(0);
  return secret;
}

test("SCN-APP-001 bootstrap link, password and TOTP sign-in, cookie flags and the origin check", async ({ page, context }) => {
  test.setTimeout(150_000);
  record(page);
  const link = compose(["logs", "--no-log-prefix", "parley"])
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l.startsWith(node1 + "/setup?token="))
    .pop();
  expect(link, "the bootstrap link in the log of node 1").toBeTruthy();
  const email = "admin@example.com";
  const password = "bootstrap admin password 1";
  await page.goto(link!);
  await page.getByLabel("Password", { exact: true }).fill(password);
  await page.getByLabel("Password again").fill(password);
  await page.getByRole("button", { name: "Create the admin account" }).click();
  await expect(page.getByText("The admin account exists.")).toBeVisible();

  await signIn(page, email, password);
  await expect(page.getByRole("heading", { name: "Apps" })).toBeVisible();
  const used = new Set<string>();
  const secret = await enrolTOTP(page, used);
  await page.getByRole("button", { name: "Sign out" }).click();

  await signIn(page, email, password);
  await expect(page.getByLabel("Code from your authenticator app")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Apps" })).toHaveCount(0);
  await page.getByLabel("Code from your authenticator app").fill("000000" === totp(secret) ? "111111" : "000000");
  await page.getByRole("button", { name: "Verify" }).click();
  await expect(page.getByText("The code is not correct.")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Apps" })).toHaveCount(0);
  await signIn(page, email, password);
  await page.getByLabel("Code from your authenticator app").fill(await freshCode(secret, used));
  await page.getByRole("button", { name: "Verify" }).click();
  await expect(page.getByRole("heading", { name: "Apps" })).toBeVisible();

  const session = (await context.cookies(node1)).find((c) => c.name === "parley.session");
  expect(session).toBeTruthy();
  expect(session!.httpOnly).toBe(true);
  expect(session!.sameSite).toBe("Lax");
  expect(session!.secure).toBe(false); // plain HTTP here; TestDashboardCookieSecureOnHTTPS covers HTTPS

  const cross = await page.request.post(node1 + "/v1/apps", {
    headers: { Origin: "http://evil.localhost" },
    data: { name: "cross-origin" },
  });
  expect(cross.status()).toBe(403);
  const same = await page.request.post(node1 + "/v1/apps", { headers: { Origin: node1 }, data: { name: "same-origin" } });
  expect(same.status()).toBe(201);
});

test("SCN-AGT-001 every dashboard call matches an operation of the OpenAPI document", async ({ page }) => {
  test.setTimeout(150_000);
  record(page);
  const { operator } = state();
  await signIn(page, operator.email, operator.password);

  await page.getByLabel("App name").fill("agt");
  await page.getByRole("button", { name: "Create app" }).click();
  await expect(page.getByText("The app exists.")).toBeVisible();
  await page.getByRole("link", { name: "agt", exact: true }).click();

  await page.getByRole("button", { name: "Suspend app" }).click();
  await page.getByRole("button", { name: "Reactivate app" }).click();
  await expect(page.getByRole("button", { name: "Suspend app" })).toBeVisible();
  await page.getByRole("button", { name: "Add secret" }).click();
  await expect(page.getByText("New secret.")).toBeVisible();
  await page.getByRole("button", { name: "Revoke" }).first().click();
  await expect(page.getByText("Revoked")).toBeVisible();

  await page.getByLabel("Allowed browser origins").fill("http://localhost:5173\nhttp://localhost:5174");
  await page.getByLabel("User tokens must expire").uncheck();
  await page.getByLabel("Longest user token lifetime in seconds").fill("7200");
  await page.getByLabel("Clients can create channels").selectOption("contacts");
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Settings saved.")).toBeVisible();
  await expect(page.getByRole("cell", { name: "client_channel_creation", exact: true })).toBeVisible();

  await page.getByLabel("User ID").fill("agt-user");
  await page.getByRole("button", { name: "Make token" }).click();
  await expect(page.getByText("Expires")).toBeVisible();
  await page.getByRole("button", { name: "Revoke all user tokens" }).click();
  await expect(page.getByText("All earlier user tokens are revoked.")).toBeVisible();

  const used = new Set<string>();
  const secret = await enrolTOTP(page, used);
  await page.getByLabel("Current code").fill(await freshCode(secret, used));
  await page.getByRole("button", { name: "Turn off two-step sign-in" }).click();
  await expect(page.getByText("Two-step sign-in is off.")).toBeVisible();
  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

  const reset = cli(["admin", "reset-password", operator.email]);
  await page.goto(reset);
  await page.getByLabel("Password", { exact: true }).fill("a new operator password");
  await page.getByLabel("Password again").fill("a new operator password");
  await page.getByRole("button", { name: "Save the password" }).click();
  await expect(page.getByText("The password is changed.")).toBeVisible();
  await signIn(page, operator.email, "a new operator password");
  await expect(page.getByRole("heading", { name: "Apps" })).toBeVisible();
  await page.goto(node1 + "/setup");
  await expect(page.getByRole("heading", { name: "Set up the first admin" })).toBeVisible();

  const doc = (await (await fetch(node1 + "/v1/openapi.json")).json()) as { paths: Record<string, Record<string, unknown>> };
  const ops = Object.entries(doc.paths).flatMap(([p, item]) =>
    Object.keys(item).map((m) => ({ method: m.toUpperCase(), re: new RegExp("^" + p.replace(/\{[^}]+\}/g, "[^/]+") + "$") })),
  );
  const unmatched = [...calls].filter((c) => {
    const [method, path] = c.split(" ");
    return !ops.some((o) => o.method === method && o.re.test(path));
  });
  expect(unmatched).toEqual([]);
  expect(calls.size).toBeGreaterThanOrEqual(20);
});
