// Access to the Compose stack that `just e2e` starts, and the state that global setup writes.
import { createHmac } from "node:crypto";
import { execFileSync, spawn } from "node:child_process";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

export const root = join(dirname(fileURLToPath(import.meta.url)), "../../..");
export const project = process.env.PARLEY_E2E_PROJECT ?? "parley-e2e";
export const node1 = process.env.PARLEY_E2E_URL ?? "http://localhost:18080";
export const node2 = process.env.PARLEY_E2E_URL_2 ?? "http://localhost:18090";
export const exampleOrigin = "http://localhost:5173";
/** The control API of the fake APNs, FCM and Web Push, and the Mailpit API (deploy/compose.fakes.yaml). */
export const fakes = process.env.PARLEY_E2E_FAKES ?? "http://localhost:19100";
export const mailpit = process.env.PARLEY_E2E_MAILPIT ?? "http://localhost:18025";
/** The example apps and the ports their servers use in the specs. */
export const examples = {
  plain: { dir: "examples/plain-html", origin: "http://localhost:5173" },
  vue: { dir: "examples/vue", origin: "http://localhost:5174" },
  react: { dir: "examples/react", origin: "http://localhost:5175" },
} as const;
export const statePath = join(root, "tests/e2e/.state/state.json");

/** Runs `docker compose` for the e2e project. */
export function compose(args: string[], input?: string): string {
  return execFileSync(
    "docker",
    ["compose", "-p", project, "-f", join(root, "deploy/compose.yaml"), "-f", join(root, "deploy/compose.fakes.yaml"), ...args],
    {
      encoding: "utf8",
      input,
      stdio: ["pipe", "pipe", "pipe"],
    },
  );
}

/** Runs the parley CLI inside node 1 with the stack's connection settings. */
export function cli(args: string[], input?: string): string {
  return compose(["exec", "-T", "parley", "sh", "/etc/parley/env.sh", ...args], input).trim();
}

export interface AppState {
  id: string;
  api_key: string;
  secret: string;
}

export interface State {
  acme: AppState;
  other: AppState;
  /** The operator; cookie is a session from global setup, so specs do not use up the sign-in limit. */
  operator: { email: string; password: string; cookie: string };
  /** Process IDs of the example servers that global setup started; global teardown stops them. */
  examplePids: number[];
}

export function state(): State {
  return JSON.parse(readFileSync(statePath, "utf8")) as State;
}

const b64 = (v: string | Buffer) => Buffer.from(v).toString("base64url");

/** Signs an HS256 JWT with an app secret. */
export function sign(secret: string, claims: Record<string, unknown>): string {
  const head = b64(JSON.stringify({ alg: "HS256", typ: "JWT" }));
  const body = b64(JSON.stringify(claims));
  return `${head}.${body}.${b64(createHmac("sha256", secret).update(`${head}.${body}`).digest())}`;
}

export const now = () => Math.floor(Date.now() / 1000);
export const serverToken = (a: AppState) => sign(a.secret, { server: true, iat: now() });
export const userToken = (a: AppState, userId: string, ttl = 3600) => sign(a.secret, { user_id: userId, iat: now(), exp: now() + ttl });

/** The canary users of the SDD fixtures that S1 uses. */
export const people = {
  ana: { id: "u_cnry7f3a_ana", name: "Cnry7f3a Ana Quill" },
  ben: { id: "ben", name: "Ben Hart" },
  rae: { id: "u_cnry91c2_rae", name: "Cnry91c2 Rae Voss" },
  mallory: { id: "mallory", name: "Mallory" },
} as const;

/** Calls the API with a server token of the app. */
export async function server<T = unknown>(a: AppState, method: string, path: string, body?: unknown, base = node1): Promise<T> {
  const res = await fetch(base + path, {
    method,
    headers: { "Parley-Api-Key": a.api_key, Authorization: "Bearer " + serverToken(a), "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text}`);
  return (text ? JSON.parse(text) : undefined) as T;
}

/** Makes a channel name that no other test run uses. */
export const unique = (prefix: string) => `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;

/** Makes the 6-digit TOTP code of RFC 6238 for a base32 secret. */
export function totp(secretB32: string, at = Date.now()): string {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const ch of secretB32.replace(/=+$/, "").toUpperCase()) bits += alphabet.indexOf(ch).toString(2).padStart(5, "0");
  const key = Buffer.from(bits.match(/.{8}/g)!.map((b) => parseInt(b, 2)));
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(at / 1000 / 30)));
  const mac = createHmac("sha1", key).update(counter).digest();
  const off = mac[mac.length - 1] & 0xf;
  return String((mac.readUInt32BE(off) & 0x7fffffff) % 1_000_000).padStart(6, "0");
}

/** Runs SQL as the database superuser in the stack's postgres container and returns its output. */
export function psql(sql: string): Promise<string> {
  return new Promise((resolve, reject) => {
    const p = spawn(
      "docker",
      [
        "compose",
        "-p",
        project,
        "-f",
        join(root, "deploy/compose.yaml"),
        "-f",
        join(root, "deploy/compose.fakes.yaml"),
        "exec",
        "-T",
        "postgres",
        "sh",
        "-c",
        'PGPASSWORD="$(cat /secrets/postgres_password)" psql -U postgres -d parley -v ON_ERROR_STOP=1 -qtA',
      ],
      { stdio: ["pipe", "pipe", "pipe"] },
    );
    let out = "";
    let err = "";
    p.stdout.on("data", (d) => (out += d));
    p.stderr.on("data", (d) => (err += d));
    p.on("close", (code) => (code === 0 ? resolve(out.trim()) : reject(new Error(`psql exited ${code}: ${err}`))));
    p.stdin.end(sql);
  });
}

/**
 * Cuts a node off from PostgreSQL for a time: pg_hba.conf rejects the node's address and its open connections end.
 * Other nodes keep working.
 */
export async function cutDatabase(service: "parley" | "parley-2", ms: number): Promise<void> {
  const container = compose(["ps", "-q", service]).trim();
  const ip = execFileSync("docker", ["inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", container], {
    encoding: "utf8",
  }).trim();
  const hba = "/var/lib/postgresql/data/pg_hba.conf";
  compose(["exec", "-T", "postgres", "sh", "-c", `sed -i '1i host all all ${ip}/32 reject # e2e-cut' ${hba}`]);
  await psql(
    `SELECT pg_reload_conf(); SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = '${nodeConnections(service)}';`,
  );
  await new Promise((r) => setTimeout(r, ms));
  compose(["exec", "-T", "postgres", "sh", "-c", `sed -i '/e2e-cut/d' ${hba}`]);
  await psql("SELECT pg_reload_conf();");
}

/** The application_name of a node's database connections: parley@<container hostname>. */
export function nodeConnections(service: "parley" | "parley-2"): string {
  return "parley@" + compose(["ps", "-q", service]).trim().slice(0, 12);
}

/** Starts an example's server against the stack and returns its process ID. Global setup starts each example once. */
export function launchExample(name: keyof typeof examples): number {
  const { acme } = state();
  const ex = examples[name];
  const child = spawn("bun", ["serve.ts"], {
    cwd: join(root, ex.dir),
    env: {
      ...process.env,
      PARLEY_URLS: `${node1},${node2}`,
      PARLEY_API_KEY: acme.api_key,
      PARLEY_APP_SECRET: acme.secret,
      PORT: new URL(ex.origin).port,
    },
    stdio: "ignore",
    detached: true,
  });
  child.unref();
  return child.pid ?? 0;
}

/**
 * Waits until the shared server of an example answers. Spec files in other workers use the same server, so no spec
 * starts or stops one.
 */
export async function useExample(name: keyof typeof examples): Promise<void> {
  const ex = examples[name];
  const end = Date.now() + 30_000;
  for (;;) {
    try {
      if ((await fetch(ex.origin + "/servers")).ok) return;
    } catch {
      // not listening yet
    }
    if (Date.now() > end) throw new Error(`the ${name} example server does not answer`);
    await new Promise((r) => setTimeout(r, 200));
  }
}

/** A third node with role `all`, which a spec may stop. It shares the stack's database and QueueBox. */
export class ExtraNode {
  readonly name: string;
  readonly url: string;
  readonly #port: number;

  /** suffix and port keep extra nodes of specs that run at the same time apart. */
  constructor(suffix = "extra", port = 18095) {
    this.name = `${project}-${suffix}`;
    this.url = `http://localhost:${port}`;
    this.#port = port;
  }

  /** Starts the node; env adds environment variables, for example PARLEY_ALLOW_PRIVATE_NETWORKS. */
  async start(env: Record<string, string> = {}): Promise<void> {
    execFileSync("docker", ["rm", "-f", this.name], { stdio: "ignore" });
    const vars = Object.entries(env).flatMap(([k, v]) => ["-e", `${k}=${v}`]);
    compose(["run", "-d", "--no-deps", "--name", this.name, "-p", `${this.#port}:8080`, ...vars, "parley", "serve"]);
    const end = Date.now() + 60_000;
    for (;;) {
      try {
        if ((await fetch(this.url + "/readyz")).ok) return;
      } catch {
        // not listening yet
      }
      if (Date.now() > end) throw new Error(`the extra node did not get ready:\n${this.logs()}`);
      await new Promise((r) => setTimeout(r, 300));
    }
  }

  /** Sends SIGTERM and waits for the exit without blocking the event loop; returns the time it took and the exit code. */
  async stop(): Promise<{ ms: number; exitCode: number }> {
    const t0 = Date.now();
    await new Promise<void>((resolve, reject) =>
      spawn("docker", ["stop", "-t", "45", this.name], { stdio: "ignore" }).on("close", (code) =>
        code === 0 ? resolve() : reject(new Error(`docker stop exited ${code}`)),
      ),
    );
    const ms = Date.now() - t0;
    const exitCode = Number(execFileSync("docker", ["inspect", "-f", "{{.State.ExitCode}}", this.name], { encoding: "utf8" }).trim());
    return { ms, exitCode };
  }

  logs(): string {
    try {
      return execFileSync("docker", ["logs", "--tail", "40", this.name], { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
    } catch {
      return "";
    }
  }

  remove(): void {
    execFileSync("docker", ["rm", "-f", this.name], { stdio: "ignore" });
  }
}

/** The session cookie of the stack operator, made once by global setup. */
export async function sessionCookie(): Promise<string> {
  return state().operator.cookie;
}

/**
 * Makes a new instance admin through the CLI and returns its session cookie. A spec that runs after SCN-AGT-001, which
 * resets the operator password and so ends the operator session, uses it.
 */
export async function newAdminSession(label: string): Promise<string> {
  const email = `${label}-${Date.now().toString(36)}@example.com`;
  const password = `${label} e2e password 1`;
  cli(["admin", "create-user", email], password + "\n");
  const res = await fetch(node1 + "/auth/sign-in/email", {
    method: "POST",
    headers: { Origin: node1, "Content-Type": "application/json" },
    body: JSON.stringify({ email, password }),
  });
  if (!res.ok) throw new Error(`sign-in of ${email}: ${res.status} ${await res.text()}`);
  return res.headers
    .getSetCookie()
    .map((c) => c.split(";")[0])
    .join("; ");
}

/** Creates an access token with a dashboard session and returns its secret. */
export async function createToken(cookie: string, body: Record<string, unknown>): Promise<string> {
  const res = await fetch(node1 + "/v1/tokens", {
    method: "POST",
    headers: { Origin: node1, Cookie: cookie, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (res.status !== 201) throw new Error(`create token: ${res.status} ${await res.text()}`);
  return ((await res.json()) as { secret: string }).secret;
}
