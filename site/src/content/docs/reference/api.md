---
title: API
description: Read the Parley REST API, authenticate a request, and handle errors, retries and pages.
sidebar:
  order: 1
---

Parley has one REST API under `/v1`. The server, the dashboard, the `parley` command and the SDKs use the same routes.
This page tells you how to read the API. The OpenAPI document lists every route.

## The OpenAPI document

Each node serves the OpenAPI 3.1 document and a reference page:

| Path                       | What it is                                                             |
| -------------------------- | ---------------------------------------------------------------------- |
| `GET /v1/openapi.json`     | The OpenAPI document as JSON.                                          |
| `GET /v1/openapi.yaml`     | The same document as YAML.                                             |
| `GET /v1/openapi-3.0.json` | The document converted to OpenAPI 3.0, for tools that do not read 3.1. |
| `GET /v1/docs`             | A reference page that you open in a browser.                           |
| `GET /v1/schemas/...`      | The JSON Schema of each type. Each response names its `$schema`.       |

```sh
curl -s http://localhost:8080/v1/openapi.json -o openapi.json
```

The repository keeps the same document in `api/openapi.json`, an OpenAPI 3.0 copy in `api/openapi-3.0.json`, and the
JSON Schemas in `api/schemas/`. To write the document without a database, run `parley openapi --out <dir>`.

Each operation has an `x-parley-caller` field. It tells you who may call the operation:

| Value            | Caller                                                                                        |
| ---------------- | --------------------------------------------------------------------------------------------- |
| `public`         | Anyone. The route needs no token.                                                             |
| `app`            | A user token, a server token, an access token, or a dashboard session with a role in the app. |
| `server`         | A server token, an access token for the app, or a dashboard app admin.                        |
| `user`           | A user token.                                                                                 |
| `moderator`      | A server token, an access token, or a dashboard app admin or app moderator.                   |
| `auditor`        | A server token, an access token, or a dashboard app admin or app auditor.                     |
| `account`        | A dashboard session or an access token.                                                       |
| `instance_admin` | A dashboard session or an access token of an instance admin.                                  |

## Authentication

Parley accepts three kinds of credentials.

### Server and user tokens

A server token and a user token are JWTs. Sign them with HS256 and an app secret. Send each request with two headers:

```http
Authorization: Bearer <token>
Parley-Api-Key: <app api key>
```

- A server token carries `"server": true` and `iat`. It acts for your backend.
- A user token carries `user_id` and `iat`. It acts as that user. By default an app requires `exp`, and a user token
  can live for at most 30 days. The app settings `require_token_expiry` and `max_user_token_ttl_s` change this.
- `POST /v1/users/{user_id}/revoke-tokens` makes the user tokens of one user that were issued before now invalid.

The server SDKs make both tokens for you. Do not sign a token in a browser: the app secret must stay on your server.

An app can also accept user tokens from your own identity provider. Set `jwks` in the app settings: `url`, `issuer`,
`audience` and optional `user_id_claim` (default `sub`). A JWKS token is always a user token, never a server token.

### Dashboard session

The dashboard signs in with a session cookie. To name an app, the dashboard sends `Parley-Api-Key` with the cookie. Your
code does not use the session.

### Access tokens

An access token is for the management API: scripts, CI and agents. Its secret starts with `pk_`. Send it as a bearer
token:

```http
Authorization: Bearer pk_...
```

- An app token acts in its own app.
- An instance token acts on the instance. To act in an app, add `Parley-Api-Key` with the API key of that app.
- Create a token with `POST /v1/tokens`, in the dashboard, or with `parley tokens create`. The answer shows the secret
  once.
- A token has one or more scopes: `read`, `write`, `admin`, `records` and `audit`. `GET` routes need `read`. Other
  methods need `write`. Keys, settings and tokens need `admin`. Exports, legal holds and erasure need `records`. Audit
  logs need `audit`.
- A token expires after 90 days by default. Set `expires_in_days` from 1 to 365.
- Parley writes one audit row for each call with an access token.

`parley login` gets an access token through the dashboard. See [the CLI reference](/reference/cli/).

### Browser origins

A browser request with an `Origin` header that is not the public URL of the instance must come from an origin in the
app setting `allowed_origins`. Parley refuses other origins with `forbidden`.

## Idempotency-Key

Each `POST` route that a server caller sends accepts an `Idempotency-Key` header. Use it to retry a send or a create
safely.

```sh
curl -X POST http://localhost:8080/v1/channels/messaging/general/messages \
  -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Parley-Api-Key: $API_KEY" \
  -H "Idempotency-Key: send-ana-0001" \
  -H "Content-Type: application/json" \
  -d '{"user_id":"ana","text":"Hello"}'
```

- A repeat with the same key and the same body within 24 hours gets the stored answer. The answer has the header
  `Idempotent-Replayed: true`.
- A repeat with the same key and another body gets `idempotency_reuse` (422).
- A repeat while the first request still runs gets `conflict` (409).
- If the first request fails with a status of 500 or more, Parley does not store the answer. You can use the key again.
- A key has at most 255 characters. The body of a request with a key is at most 1 MB.
- Parley ignores the header on user token calls and on methods other than `POST`.

## Errors

Every error is an RFC 9457 problem with the content type `application/problem+json`:

```json
{
  "type": "https://github.com/alternayte/parley/blob/main/docs/problems.md#not-member",
  "title": "The channel does not exist or the user is not a member",
  "status": 404,
  "detail": "channel messaging:general not found",
  "code": "not_member",
  "next_action": "Add the user to the channel with a server token."
}
```

| Field         | Meaning                                                                  |
| ------------- | ------------------------------------------------------------------------ |
| `code`        | A stable code. Use it in your code, not `title` or `detail`.             |
| `title`       | A short text for the code.                                               |
| `status`      | The HTTP status.                                                         |
| `detail`      | What went wrong in this request.                                         |
| `field`       | The field or header that caused the error, when there is one.            |
| `next_action` | The one action that fixes the error.                                     |
| `errors`      | For `validation_failed` and some other codes: one item for each problem. |

A `rate_limited` or `slow_mode` answer has a `Retry-After` header in seconds. Wait that time, then send the request
again.

Each answer has an `X-Request-Id` header. Give the ID to the operator when a request fails with `internal`. You can send
your own `X-Request-Id`.

The [problems reference](/reference/problems/) lists every code.

## Pages

List routes return one page at a time. A page has at most `limit` items. Each route documents its default and its
maximum `limit`.

| Route                                                                        | Next page                                                                                  |
| ---------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------ |
| `GET /v1/channels`                                                           | Send `next_cursor` from the answer as `cursor`.                                            |
| `GET /v1/search`                                                             | Send `next_cursor` from the answer as `cursor`.                                            |
| `GET /v1/notifications`                                                      | Send `next` from the answer as `cursor`.                                                   |
| `GET /v1/users`                                                              | Send `next` from the answer as `after`.                                                    |
| `GET /v1/channels/{type}/{id}/messages`                                      | Send `before` or `after` with a `seq`. Use `around` to center on one `seq`.                |
| `GET /v1/messages/{message_id}/replies`                                      | Send `after` with a `seq`.                                                                 |
| `GET /v1/audit`, `GET /v1/flags`, `GET /v1/webhooks/{webhook_id}/deliveries` | Send `before` with the ID or the time of the last item. The route description names which. |

The last page has no `next_cursor` or `next`.

## View as a member

With a server token or as a dashboard app admin, some read routes accept `as_user`. Parley then renders the content as
that member sees it, with the member's [disclosure level](/guides/disclosure/). Each use writes an audit row.

## SDKs

The SDKs come from the OpenAPI document. Do not edit the generated code. Each SDK is under the Apache License 2.0.

| Package                               | Path         | Use                                                                                                |
| ------------------------------------- | ------------ | -------------------------------------------------------------------------------------------------- |
| `@parley/client`                      | `sdk/client` | Browsers, Node 22 or later, and React Native. The connection, a store and sends with a user token. |
| `@parley/react`                       | `sdk/react`  | React hooks over `@parley/client`.                                                                 |
| `@parley/widget`                      | `sdk/widget` | Custom elements for the inbox, a channel and a launcher.                                           |
| `@parley/server`                      | `sdk/server` | Node and Bun backends. The REST API, token creation and webhook signature checks.                  |
| `github.com/alternayte/parley/sdk/go` | `sdk/go`     | Go backends. The REST API, token creation and webhook signature checks.                            |
| `Parley.Server.Sdk`                   | `sdk/dotnet` | .NET backends. The REST API, token creation and webhook signature checks.                          |

A server SDK makes a fresh server token for each request:

```ts
import { createParleyClient, upsertUsers } from "@parley/server";

const client = createParleyClient({ baseUrl: "https://chat.acme.example", apiKey, secret });
await upsertUsers({ client, body: { users: [{ id: "ana", name: "Ana" }] } });
```

```go
c, err := parley.NewServerClient("https://chat.acme.example", apiKey, secret)
res, err := c.UpsertUsersWithResponse(ctx, parley.UpsertUsersJSONRequestBody{Users: []parley.UserInput{{Id: "ana"}}})
```

```csharp
var api = ParleyApi.ForServer("https://chat.acme.example", apiKey, secret);
```

The client SDK takes a `tokenProvider` function. Your backend makes the user token, and the function fetches it:

```ts
import { ParleyClient } from "@parley/client";

const parley = new ParleyClient({
  baseUrl: "https://chat.acme.example",
  apiKey,
  tokenProvider: () => fetch("/api/parley-token").then((r) => r.text()),
});
```

A failed call in `@parley/client` throws `ParleyError`. Its `problem` field holds the problem body.
