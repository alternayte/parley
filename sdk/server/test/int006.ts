// SCN-INT-006 check of @parley/server against a running node. The Go test TestSCN_INT_006_ServerSDKs runs it with
// the environment below and expects exit code 0.
import {
  createChannel,
  createParleyClient,
  createUserToken,
  sendMessage,
  upsertUsers,
  verifyWebhook,
  WebhookSignatureError,
} from "../src/index.ts";

const env = (k: string) => {
  const v = process.env[k];
  if (!v) throw new Error(k + " is not set");
  return v;
};
const baseUrl = env("PARLEY_URL");
const apiKey = env("PARLEY_API_KEY");
const secret = env("PARLEY_SECRET");
const run = env("RUN_ID");
const client = createParleyClient({ baseUrl, apiKey, secret });
const must = <T>(r: { data?: T; error?: unknown; response?: Response }): T => {
  if (!r.response?.ok || r.data === undefined) throw new Error(`${r.response?.url}: ${r.response?.status} ${JSON.stringify(r.error)}`);
  return r.data;
};

const a = `${run}-ts-a`;
const b = `${run}-ts-b`;
must(
  await upsertUsers({
    client,
    body: {
      users: [
        { id: a, name: "TS A" },
        { id: b, name: "TS B" },
      ],
    },
  }),
);
must(await createChannel({ client, body: { type: "messaging", id: `${run}-ts`, members: [{ user_id: a }, { user_id: b }] } }));
const sent = must(
  await sendMessage({ client, path: { type: "messaging", id: `${run}-ts` }, body: { user_id: a, text: "from the TS SDK" } }),
);
if (sent.text !== "from the TS SDK") throw new Error("the message text came back changed");

const token = createUserToken(secret, a, 600);
const res = await fetch(`${baseUrl}/v1/channels`, { headers: { "Parley-Api-Key": apiKey, Authorization: "Bearer " + token } });
const page = (await res.json()) as { channels?: { channel: { cid: string } }[] };
if (res.status !== 200 || !page.channels?.some((c) => c.channel.cid === `messaging:${run}-ts`)) {
  throw new Error(`the user token did not work: ${res.status}`);
}

const body = Buffer.from(env("WEBHOOK_BODY_B64"), "base64");
const event = verifyWebhook({ secret: env("WEBHOOK_SECRET"), body, signature: env("WEBHOOK_SIG"), timestamp: env("WEBHOOK_TS") });
if (event.type !== "webhook.test") throw new Error("the typed event has type " + event.type);
const changed = Buffer.concat([body.subarray(0, body.length - 1), Buffer.from(" }")]);
try {
  verifyWebhook({ secret: env("WEBHOOK_SECRET"), body: changed, signature: env("WEBHOOK_SIG"), timestamp: env("WEBHOOK_TS") });
  throw new Error("a changed body passed the signature check");
} catch (err) {
  if (!(err instanceof WebhookSignatureError)) throw err;
}
console.log("ok");
