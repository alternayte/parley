import { expect, test, type Page } from "@playwright/test";
import { cli, compose, ExtraNode, fakes, mailpit, node1, server, state, totp, type AppState } from "../lib/stack";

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

/** Opens the dashboard with the operator session of global setup, so a spec does not use up the sign-in limit. */
async function useSession(page: Page, base = node1): Promise<void> {
  const host = new URL(base).hostname;
  await page.context().addCookies(
    state()
      .operator.cookie.split("; ")
      .map((c) => {
        const i = c.indexOf("=");
        return { name: c.slice(0, i), value: c.slice(i + 1), domain: host, path: "/" };
      }),
  );
  await page.goto(base + "/");
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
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

test("SCN-UX-005 an admin sets up an app with a double-blind channel type, a webhook and APNs through the dashboard", async ({ page }) => {
  test.setTimeout(180_000);
  // The webhook receiver is on the Compose network, so this node allows private networks; the other nodes do not.
  const extra = new ExtraNode("ux5", 18096);
  await extra.start({ PARLEY_ALLOW_PRIVATE_NETWORKS: "true", PARLEY_PUBLIC_URL: extra.url });
  try {
    const base = extra.url;
    const creds = (await (await fetch(fakes + "/apns/credentials")).json()) as { key_p8: string; key_id: string; team_id: string };
    await useSession(page, base);

    await page.getByLabel("App name").fill("ux5");
    await page.getByRole("button", { name: "Create app" }).click();
    await expect(page.getByText("The app exists.")).toBeVisible();
    const value = (label: string) => page.locator(".copy", { hasText: label }).locator("code").innerText();
    const app: AppState = { id: "", api_key: await value("API key"), secret: await value("App secret") };
    await page.getByRole("link", { name: "ux5", exact: true }).click();
    app.id = page.url().split("/apps/")[1].split("/")[0];

    await page.getByRole("link", { name: "Policy templates" }).click();
    await page.getByLabel("Name").fill("double blind");
    await page.getByLabel("Preset").selectOption("peer_review_double_blind");
    await page.getByRole("button", { name: "Create the template" }).click();
    await page.getByLabel("Channel type name").fill("review");
    await page.getByRole("button", { name: "Create the channel type" }).click();
    await expect(page.getByText("Created the channel type review.")).toBeVisible();

    await page.getByRole("link", { name: "Webhooks" }).click();
    await page.getByLabel("URL").fill("https://fakes:9104/ux5");
    await page.getByRole("button", { name: "Add webhook" }).click();
    await page.getByRole("button", { name: "Send a test" }).click();
    await expect(page.getByText("The test call got HTTP 200.")).toBeVisible();
    const got = (await (await fetch(fakes + "/received?prefix=/ux5")).json()) as { header: Record<string, string[]>; body: string }[];
    expect(got.length).toBe(1);
    expect(got[0].body).toContain("webhook.test");

    await page.getByRole("link", { name: "Push and email" }).click();
    const add = page.getByRole("form", { name: "New provider" });
    await page.getByLabel("Add a provider").selectOption("apns");
    await add.getByLabel("Key ID").fill(creds.key_id);
    await add.getByLabel("Team ID").fill(creds.team_id);
    await add.getByLabel("Bundle ID").fill("com.example.review");
    await add.getByLabel("Key file (.p8)").fill(creds.key_p8);
    await add.getByRole("button", { name: "Add provider" }).click();
    const apns = page.getByRole("article", { name: "APNs (iOS) default" });
    await apns.getByRole("button", { name: "Test provider" }).click();
    await expect(apns.getByText("The credentials work.")).toBeVisible();

    const members = [
      { user_id: "ux5-author", party: "author" },
      { user_id: "ux5-reviewer", party: "reviewer" },
      { user_id: "ux5-editor", party: "editor" },
    ];
    await server(app, "POST", "/v1/users", { users: members.map((m) => ({ id: m.user_id, name: m.user_id })) }, base);
    await server(app, "POST", "/v1/channels", { type: "review", id: "r1", name: "Review 1", members }, base);
    await server(app, "POST", "/v1/channels/review/r1/messages", { user_id: "ux5-reviewer", text: "Section 3 needs a source." }, base);
    await page.getByRole("link", { name: "Channels" }).click();
    await page
      .getByRole("row", { name: /review:r1/ })
      .getByRole("button", { name: "Open" })
      .click();
    await page.getByLabel("Member").selectOption("ux5-author");
    await page.getByRole("button", { name: "View as this member" }).click();
    await expect(page.locator(".preview")).toContainText("Seen as a member of Author");
    await expect(page.locator(".preview")).toContainText("Section 3 needs a source.");
    await expect(page.locator(".preview")).not.toContainText("ux5-reviewer");

    // A backup of this stack is restored into a stack without the fakes (SCN-AGT-006): remove the provider.
    await page.getByRole("link", { name: "Push and email" }).click();
    await apns.getByRole("button", { name: "Delete provider" }).click();
    await expect(apns).toHaveCount(0);
  } finally {
    extra.remove();
  }
});

test("SCN-UX-006 wrong SMTP, APNs, FCM, webhook and JWKS settings each show a plain error with one next action", async ({ page }) => {
  test.setTimeout(150_000);
  record(page);
  const creds = (await (await fetch(fakes + "/apns/credentials")).json()) as {
    key_p8: string;
    key_id: string;
    team_id: string;
    wrong_key_p8: string;
  };
  const wrongAccount = await (await fetch(fakes + "/fcm/service-account?wrong=1")).text();
  const account = await (await fetch(fakes + "/fcm/service-account")).text();
  await useSession(page);

  /** Expects the alert of a failed test: a plain error and one next action. */
  const failed = async (scope: ReturnType<Page["locator"]>) => {
    const alert = scope.getByRole("alert");
    await expect(alert).toBeVisible();
    const lines = (await alert.innerText())
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean);
    expect(lines.length, lines.join(" | ")).toBe(2);
    expect(lines[0].length).toBeGreaterThan(0);
    expect(lines[1].length).toBeGreaterThan(0);
  };

  // SMTP at the instance level: a closed port, then Mailpit.
  await page.getByRole("link", { name: "Instance" }).click();
  await page.getByLabel("SMTP host").fill("mailpit");
  await page.getByLabel("Encryption").selectOption("none");
  await page.getByLabel("Port (leave empty for the default)").fill("2525");
  await page.getByLabel("From", { exact: true }).fill("Acme Chat <chat@example.com>");
  await page.getByRole("button", { name: "Save SMTP settings" }).click();
  await page.getByLabel("Send a test email to").fill("ops@example.com");
  await page.getByRole("button", { name: "Send test email" }).click();
  await failed(page.locator("section"));
  await page.getByLabel("Port (leave empty for the default)").fill("1025");
  await page.getByRole("button", { name: "Save SMTP settings" }).click();
  await page.getByRole("button", { name: "Send test email" }).click();
  await expect(page.getByText("The test email went out. Check the inbox.")).toBeVisible();
  const mails = (await (await fetch(mailpit + "/api/v1/search?query=" + encodeURIComponent("to:ops@example.com"))).json()) as {
    messages: unknown[];
  };
  expect(mails.messages.length).toBeGreaterThan(0);

  await page.getByRole("link", { name: "Apps" }).click();
  await page.getByLabel("App name").fill("ux6");
  await page.getByRole("button", { name: "Create app" }).click();
  await expect(page.getByText("The app exists.")).toBeVisible();
  await page.getByRole("link", { name: "ux6", exact: true }).click();

  // JWKS: a URL that the outbound guard refuses.
  await page.getByLabel("JWKS URL").fill("https://fakes:9100/jwks.json");
  await page.getByRole("button", { name: "Test the JWKS URL" }).click();
  await failed(page.locator("section"));

  // Webhook: a private address.
  await page.getByRole("link", { name: "Webhooks" }).click();
  await page.getByLabel("URL").fill("https://fakes:9100/hook");
  await page.getByRole("button", { name: "Add webhook" }).click();
  await page.getByRole("button", { name: "Send a test" }).click();
  await failed(page.locator("section"));

  // Push: a wrong APNs key, a wrong FCM account, then the right APNs key.
  await page.getByRole("link", { name: "Push and email" }).click();
  const add = page.getByRole("form", { name: "New provider" });
  await page.getByLabel("Add a provider").selectOption("apns");
  await add.getByLabel(/^Name/).fill("wrong");
  await add.getByLabel("Key ID").fill(creds.key_id);
  await add.getByLabel("Team ID").fill(creds.team_id);
  await add.getByLabel("Bundle ID").fill("com.example.chat");
  await add.getByLabel("Key file (.p8)").fill(creds.wrong_key_p8);
  await add.getByRole("button", { name: "Add provider" }).click();
  const wrongApns = page.getByRole("article", { name: "APNs (iOS) wrong" });
  await wrongApns.getByRole("button", { name: "Test provider" }).click();
  await failed(wrongApns);

  await page.getByLabel("Add a provider").selectOption("fcm");
  await add.getByLabel("Service account key file (JSON)").fill(wrongAccount);
  await add.getByRole("button", { name: "Add provider" }).click();
  const fcm = page.getByRole("article", { name: "FCM (Android) default" });
  await fcm.getByRole("button", { name: "Test provider" }).click();
  await failed(fcm);
  await fcm.getByText("Change settings").click();
  await fcm.getByLabel(/^New service account key file/).fill(account);
  await fcm.getByRole("button", { name: "Save provider" }).click();
  await fcm.getByRole("button", { name: "Test provider" }).click();
  await expect(fcm.getByText("The credentials work.")).toBeVisible();

  await page.getByLabel("Add a provider").selectOption("apns");
  await add.getByLabel("Key ID").fill(creds.key_id);
  await add.getByLabel("Team ID").fill(creds.team_id);
  await add.getByLabel("Bundle ID").fill("com.example.chat");
  await add.getByLabel("Key file (.p8)").fill(creds.key_p8);
  await add.getByRole("button", { name: "Add provider" }).click();
  const apns = page.getByRole("article", { name: "APNs (iOS) default" });
  await apns.getByRole("button", { name: "Test provider" }).click();
  await expect(apns.getByText("The credentials work.")).toBeVisible();
  // SCN-AGT-006 runs the doctor here and in a restored stack without the fakes: remove what this spec stored.
  for (const p of [wrongApns, apns, fcm]) {
    await p.getByRole("button", { name: "Delete provider" }).click();
    await expect(p).toHaveCount(0);
  }

  // The app SMTP override: a private address that the outbound guard refuses at save.
  await page.getByLabel("SMTP host").fill("mailpit");
  await page.getByLabel("Encryption").selectOption("none");
  await page.getByLabel("Port (leave empty for the default)").fill("1025");
  await page.getByLabel("From", { exact: true }).fill("Acme Chat <chat@example.com>");
  await page.getByRole("button", { name: "Save SMTP settings" }).click();
  await expect(page.getByRole("alert")).toBeVisible();

  await page.getByRole("link", { name: "Instance" }).click();
  await page.getByRole("button", { name: "Delete SMTP settings" }).click();
  await expect(page.getByRole("button", { name: "Delete SMTP settings" })).toHaveCount(0);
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
