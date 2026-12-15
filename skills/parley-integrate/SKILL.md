---
name: parley-integrate
description: Connect an application to a Parley instance - create an app, sign server and user tokens in the backend, upsert users, create channels, embed the widget and receive signed webhooks. Use when the user asks to add chat or messaging to an app with Parley, or to wire Parley tokens, users, the widget or webhooks.
---

# Integrate Parley into an app

The customer's backend owns sign-in. It signs Parley tokens with the app secret:

- A server token (claims `server: true` and `iat`) acts for the backend: users, channels, webhooks.
- A user token (claims `user_id`, `iat` and `exp`) acts for one user in the browser or the mobile app.

Every request sends the API key in `Parley-Api-Key` and the token in `Authorization: Bearer`. Errors are RFC 9457
problem details with `code` and `next_action`: read `next_action` and do what it says.

## Set the values

You need an access token with the `admin` scope for the instance. The skill `parley-install` shows how to make one.

```sh title="Your values"
export PARLEY_URL=https://chat.example.com          # the instance
export PARLEY_TOKEN=pk_...                           # an access token with the admin scope
export PARLEY_WEBHOOK_URL=https://api.example.com/parley/webhook   # an HTTPS endpoint of the backend
export PARLEY_ORIGIN=https://app.example.com          # the origin of the web app that loads the widget
```

The commands use the `parley` CLI through a function. On a Compose host, run them in the `deploy` folder; the CLI runs
in the node container, where node 1 is at `http://localhost:8080`. With the `parley` binary on your machine, use
`remote() { parley "$@"; }` instead.

```sh
remote() { docker compose exec -T -e PARLEY_URL=http://localhost:8080 -e PARLEY_TOKEN="$PARLEY_TOKEN" parley parley "$@"; }
```

## Create the app

The answer holds the API key and the app secret. The secret is shown once: store it in the backend's secret store.

```sh
app=$(remote apps create --data '{"name":"shop"}' --json)
PARLEY_APP_ID=$(printf '%s' "$app" | jq -r .app.id)
PARLEY_API_KEY=$(printf '%s' "$app" | jq -r .app.api_key)
PARLEY_APP_SECRET=$(printf '%s' "$app" | jq -r .secret)
```

Allow the origin of the web app, so the browser can call Parley:

```sh
remote api PATCH "/v1/apps/$PARLEY_APP_ID/settings" --data "{\"allowed_origins\":[\"$PARLEY_ORIGIN\"]}" >/dev/null
```

## Sign tokens in the backend

In TypeScript, `@parley/server` signs both tokens and calls the API with a server token:

```ts
import { createParleyClient, createUserToken, upsertUsers } from "@parley/server";

const parley = createParleyClient({ baseUrl: PARLEY_URL, apiKey: PARLEY_API_KEY, secret: PARLEY_APP_SECRET });
await upsertUsers({ client: parley, body: { users: [{ id: user.id, name: user.name }] } });
const token = createUserToken(PARLEY_APP_SECRET, user.id, 3600); // give it to the signed-in user
```

In Go use `CreateUserToken` and `CreateServerToken` of the Go SDK; in .NET use `ParleyTokens`. A token is a JWT with
HS256, so any JWT library works. The same tokens with `openssl`:

```sh
b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
jwt() {
  head=$(printf '{"alg":"HS256","typ":"JWT"}' | b64url)
  body=$(printf '%s' "$1" | b64url)
  sig=$(printf '%s.%s' "$head" "$body" | openssl dgst -sha256 -hmac "$PARLEY_APP_SECRET" -binary | b64url)
  printf '%s.%s.%s' "$head" "$body" "$sig"
}
now=$(date +%s)
SERVER_TOKEN=$(jwt "{\"server\":true,\"iat\":$now}")
ANA_TOKEN=$(jwt "{\"user_id\":\"ana\",\"iat\":$now,\"exp\":$((now + 3600))}")
```

## Upsert users and create a channel

Upsert each user before the first token of that user, and again when the name or the image changes. A call takes up
to 100 users.

```sh
api() { # method path token [body]
  curl -fsS -X "$1" "$PARLEY_URL$2" -H "Parley-Api-Key: $PARLEY_API_KEY" -H "Authorization: Bearer $3" \
    -H "Content-Type: application/json" ${4:+-d "$4"}
}
api POST /v1/users "$SERVER_TOKEN" '{"users":[{"id":"ana","name":"Ana"},{"id":"ben","name":"Ben"}]}' >/dev/null
api POST /v1/channels "$SERVER_TOKEN" '{"type":"messaging","id":"order-1042","name":"Order 1042","members":[{"user_id":"ana"},{"user_id":"ben"}]}' >/dev/null
api POST /v1/channels/messaging/order-1042/messages "$ANA_TOKEN" '{"text":"Is the order on its way?"}' | jq -e .id >/dev/null
```

A channel is addressed by its cid, `type:id`. Each app starts with the channel type `messaging`.

## Embed the widget

The widget is a set of custom elements. `Parley.init` takes a token provider: a function that asks the backend for a
new user token.

```html
<script src="https://cdn.jsdelivr.net/npm/@parley/widget/dist/parley-widget.js"></script>
<parley-inbox id="inbox"></parley-inbox>
<parley-channel id="channel" cid="messaging:order-1042"></parley-channel>
<script>
  Parley.init({
    baseUrl: "https://chat.example.com",
    apiKey: "<api key>",
    tokenProvider: async () => (await (await fetch("/parley/token", { method: "POST" })).json()).token,
  });
</script>
```

For React use `@parley/react`; for a custom UI use `@parley/client`. Runnable examples for plain HTML, Vue, React,
Next.js and ASP.NET Core: https://parley-docs.pages.dev/llms.txt (section Examples).

## Receive webhooks

Create the webhook with a server token. Leave out `events` to receive every event. The answer holds the signing
secret once.

```sh
hook=$(api POST /v1/webhooks "$SERVER_TOKEN" "{\"url\":\"$PARLEY_WEBHOOK_URL\",\"events\":[\"message.new\"]}")
PARLEY_WEBHOOK_ID=$(printf '%s' "$hook" | jq -r .id)
PARLEY_WEBHOOK_SECRET=$(printf '%s' "$hook" | jq -r .secret)
remote webhooks get "$PARLEY_WEBHOOK_ID" --app "$PARLEY_APP_ID" --json | jq -e .id >/dev/null
```

Check every request in the backend before you use it. The signature is HMAC-SHA256 of `<timestamp>.<raw body>`:

```ts
import { verifyWebhook, WebhookSignatureError } from "@parley/server";

const event = verifyWebhook({
  secret: PARLEY_WEBHOOK_SECRET,
  body: rawBody, // the bytes as received, before any JSON parse
  signature: req.headers.get("X-Parley-Signature"),
  timestamp: req.headers.get("X-Parley-Timestamp"),
});
```

Answer 2xx within 5 seconds. Parley retries a failed call, and pauses a webhook that fails most calls for an hour.
To see the attempts, run `remote deliveries list "$PARLEY_WEBHOOK_ID" --app "$PARLEY_APP_ID"`. To send one again, run
`remote deliveries resend <webhook_id> <delivery_id> --app "$PARLEY_APP_ID"`.

## Rules

- Never send the app secret or a server token to a browser or a mobile app.
- Never put a user's name or image into message text or `custom` to show who wrote it: the API returns each person
  as the viewer may see them.
- Use the generated clients of the SDKs, not hand-written HTTP calls, in application code.
