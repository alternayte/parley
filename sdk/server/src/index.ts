// @parley/server: the Parley REST API for a customer's backend, plus token creation, webhook signature checks and
// typed webhook events.
import { createHmac, timingSafeEqual } from "node:crypto";
import { createClient, type Client } from "./gen/client/index.ts";
import type { WebhookPayload } from "./gen/types.gen.ts";

export * from "./gen/sdk.gen.ts";
export type * from "./gen/types.gen.ts";

const b64url = (v: string | Buffer) => Buffer.from(v).toString("base64url");

function signJWT(secret: string, claims: Record<string, unknown>): string {
  const head = b64url(JSON.stringify({ alg: "HS256", typ: "JWT" }));
  const body = b64url(JSON.stringify(claims));
  const sig = createHmac("sha256", secret).update(`${head}.${body}`).digest();
  return `${head}.${body}.${b64url(sig)}`;
}

const nowSeconds = () => Math.floor(Date.now() / 1000);

/** Makes a user token for one user, signed with an app secret. ttlSeconds 0 makes a token without expiry. */
export function createUserToken(secret: string, userId: string, ttlSeconds = 3600): string {
  if (!userId) throw new Error("userId is empty");
  const iat = nowSeconds();
  return signJWT(secret, ttlSeconds > 0 ? { user_id: userId, iat, exp: iat + ttlSeconds } : { user_id: userId, iat });
}

/** Makes a server token, signed with an app secret. It acts for the customer's backend. */
export function createServerToken(secret: string): string {
  return signJWT(secret, { server: true, iat: nowSeconds() });
}

export interface ParleyServerOptions {
  /** The Parley base URL, for example https://chat.example.com. */
  baseUrl: string;
  /** The public API key of the app. */
  apiKey: string;
  /** An app secret. The client makes a fresh server token for every request. */
  secret: string;
}

/**
 * Makes a client for the generated API functions: pass it as `client` in their options.
 *
 * ```ts
 * const client = createParleyClient({ baseUrl, apiKey, secret });
 * await upsertUsers({ client, body: { users: [{ id: "ana", name: "Ana" }] } });
 * ```
 */
export function createParleyClient(o: ParleyServerOptions): Client {
  const client = createClient({ baseUrl: o.baseUrl.replace(/\/$/, "") });
  client.interceptors.request.use((req) => {
    req.headers.set("Parley-Api-Key", o.apiKey);
    req.headers.set("Authorization", "Bearer " + createServerToken(o.secret));
    return req;
  });
  return client;
}

/** The error of verifyWebhook. */
export class WebhookSignatureError extends Error {}

export interface VerifyOptions {
  /** The webhook secret (whsec_...). */
  secret: string;
  /** The raw request body, exactly as received. */
  body: string | Uint8Array;
  /** The value of X-Parley-Signature. */
  signature: string | null | undefined;
  /** The value of X-Parley-Timestamp. */
  timestamp: string | null | undefined;
  /** The largest age of a request in seconds. Default 300. */
  toleranceSeconds?: number;
}

/**
 * Checks the signature of a webhook request and returns the typed event. It throws WebhookSignatureError when the
 * signature does not match the body, or when the timestamp is older than the tolerance.
 */
export function verifyWebhook(o: VerifyOptions): WebhookPayload {
  const ts = Number(o.timestamp);
  if (!o.timestamp || !Number.isInteger(ts)) throw new WebhookSignatureError("X-Parley-Timestamp is missing");
  if (Math.abs(nowSeconds() - ts) > (o.toleranceSeconds ?? 300)) throw new WebhookSignatureError("the timestamp is outside the tolerance");
  const sig = (o.signature ?? "").trim();
  if (!sig.startsWith("v1=")) throw new WebhookSignatureError("X-Parley-Signature is missing or not v1");
  const body = typeof o.body === "string" ? Buffer.from(o.body) : Buffer.from(o.body);
  const want = createHmac("sha256", o.secret).update(`${ts}.`).update(body).digest();
  const got = Buffer.from(sig.slice(3), "hex");
  if (got.length !== want.length || !timingSafeEqual(got, want)) throw new WebhookSignatureError("the signature does not match the body");
  return JSON.parse(body.toString("utf8")) as WebhookPayload;
}
