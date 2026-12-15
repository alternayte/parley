---
title: Webhooks
description: Send signed events from Parley to your backend, check the signature, and handle retries and failures.
---

A webhook sends events of one app to an HTTP endpoint of your backend. Parley signs each call with the secret of the
webhook. Parley retries a failed call on a fixed schedule and keeps a log of each attempt for 14 days.

An app can have at most 10 webhooks. The app limit `webhooks_per_app` (0 to 10) can make the number smaller. The webhook routes need a server token.

## Create a webhook

```sh
curl -s -X POST "$PARLEY_URL/v1/webhooks" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"url": "https://acme.example.com/parley", "events": ["message.*", "member.added"]}'
```

The answer holds the webhook `id` and its `secret`, for example `whsec_...`. Store the secret. Parley shows it only in
this answer.

The body takes these fields:

| Field        | Value                                                                                       |
| ------------ | ------------------------------------------------------------------------------------------- |
| `url`        | An absolute `http` or `https` URL, at most 2,000 characters, with no user name or password. |
| `events`     | Event types or patterns. Leave it out, or send an empty list, to get every event.           |
| `disclosure` | `full` (default) or `handles`. See [Disclosure of people](#disclosure-of-people).           |
| `status`     | `active` (default), `paused` or `disabled`.                                                 |

Parley refuses a URL that points to a private address. To call a receiver on a private network, set
`PARLEY_ALLOW_PRIVATE_NETWORKS=true` on the nodes. To trust a private certificate authority, set
`PARLEY_EXTRA_CA_FILE` to a PEM file.

You can also declare webhooks in `parley.yaml`. See [Configuration](/guides/configuration/).

## Event filters

`events` holds at most 50 entries. Each entry is one of these:

- An event type, for example `message.new`.
- A prefix pattern, for example `message.*`. It matches every type that starts with `message.`.
- `*`, which matches every type.

Parley refuses an entry that matches no event type.

These are the event types:

| Group         | Types                                                                                                                                                                    |
| ------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Messages      | `message.new`, `message.updated`, `message.deleted`, `message.read`                                                                                                      |
| Reactions     | `reaction.new`, `reaction.deleted`                                                                                                                                       |
| Channels      | `channel.created`, `channel.updated`, `channel.deleted`, `channel.truncated`, `channel.hidden`, `channel.visible`, `channel.stage_changed`, `channel.legal_hold_changed` |
| Members       | `member.added`, `member.removed`, `member.updated`                                                                                                                       |
| Users         | `user.presence.changed`, `user.updated`, `user.banned`, `user.unbanned`, `user.deleted`                                                                                  |
| Notifications | `notification.new`, `notification.read`, `notification.deleted`, `notification.push_requested`, `notification.email_requested`                                           |
| Moderation    | `flag.new`, `report.new`                                                                                                                                                 |
| Test          | `webhook.test`                                                                                                                                                           |

## The call

Parley sends a `POST` with a JSON body. The body is the event with two more fields:

```json
{
  "event_id": 18234,
  "webhook_id": "0b6f5a52-6a0e-4c43-9a8e-2f1d6b0c9e11",
  "type": "message.new",
  "cid": "messaging:general",
  "seq": 57,
  "created_at": "2026-12-15T10:04:05.123456Z",
  "message": { "id": "…", "text": "hello", "user": { "id": "ana", "name": "Ana", "level": "full" } }
}
```

`event_id` increases with each event. Use it to order events and to find duplicates.

The call has these headers:

| Header                 | Value                                                            |
| ---------------------- | ---------------------------------------------------------------- |
| `X-Parley-Signature`   | `v1=` and the hex HMAC-SHA256 of the body. See below.            |
| `X-Parley-Timestamp`   | The time of the call in Unix seconds.                            |
| `X-Parley-Webhook-Id`  | The webhook ID.                                                  |
| `X-Parley-Delivery-Id` | The delivery ID. It is the same for every retry of one delivery. |
| `X-Parley-Attempt`     | The attempt number. The first attempt is `0`.                    |
| `User-Agent`           | `Parley-Webhooks/1`                                              |

Answer with a 2xx status within 5 seconds. Every other answer, and a timeout, is a failure.

## Check the signature

The signature is:

```text
v1=hex( HMAC-SHA256( secret, X-Parley-Timestamp + "." + raw body ) )
```

The key is the full secret, `whsec_` included.

1. Read the raw body. Do not parse it and encode it again.
2. Compute the HMAC over the timestamp, a dot and the raw body.
3. Compare it with `X-Parley-Signature` in constant time.
4. Refuse a timestamp that is more than 5 minutes from your clock.

The server SDKs do these steps.

TypeScript, with `@parley/server`:

```ts
import { verifyWebhook, WebhookSignatureError } from "@parley/server";

const event = verifyWebhook({
  secret: process.env.PARLEY_WEBHOOK_SECRET!,
  body: rawBody,
  signature: req.headers.get("X-Parley-Signature"),
  timestamp: req.headers.get("X-Parley-Timestamp"),
});
```

Go, with `github.com/alternayte/parley/sdk/go`:

```go
body, _ := io.ReadAll(r.Body)
event, err := parley.VerifyWebhookRequest(secret, r, body)
if err != nil {
	http.Error(w, "bad signature", http.StatusUnauthorized)
	return
}
```

C#, with `Parley.Server.Sdk`:

```csharp
var evt = ParleyWebhooks.Verify(secret, body,
    Request.Headers["X-Parley-Signature"], Request.Headers["X-Parley-Timestamp"]);
```

Each function throws or returns an error when the signature does not match, or when the timestamp is more than 5
minutes old. Each takes an optional tolerance.

## Disclosure of people

With `disclosure` set to `full`, the webhook gets every person at `full`: the user ID, the name and the image.

With `disclosure` set to `handles`, the webhook gets every person at most as an alias with a handle. A handles
webhook gets only channel events. It gets no user events and no `notification.push_requested` or
`notification.email_requested` events.

A policy can set `server_view` to `handles`. Then every webhook gets handles for that channel. See
[Disclosure](/guides/disclosure/).

## Retries

Parley retries a failed call after these waits: 1 minute, 5 minutes, 30 minutes, 2 hours, 6 hours, 12 hours and 24
hours. After the last retry fails, the delivery is dead.

Parley makes at most 4 calls per app at a time on each node. The instance setting
`delivery.webhook_concurrency_per_app` (1 to 32) changes this number. A node reads the setting again every 30 seconds.

Parley pauses a webhook when more than 90 % of at least 50 attempts in the last hour fail. A paused webhook gets no
calls. Parley writes a `webhook.paused` row to the audit log. To resume it, set `status` to `active`:

```sh
curl -s -X PATCH "$PARLEY_URL/v1/webhooks/<webhook id>" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"status": "active"}'
```

`PATCH` also changes `url`, `events` and `disclosure`. `DELETE /v1/webhooks/{webhook_id}` deletes a webhook. Its
pending deliveries then deliver nothing.

## Send a test event

```sh
curl -s -X POST "$PARLEY_URL/v1/webhooks/<webhook id>/test" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN"
```

Parley sends a signed `webhook.test` event now and waits for the answer. The answer has `ok` and `http_status`. When
the call fails, it also has `error` and `next_action`.

## The deliveries log

```sh
curl -s "$PARLEY_URL/v1/webhooks/<webhook id>/deliveries?status=failed&limit=50" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN"
```

The log lists each attempt of the last 14 days, newest first. Each entry has `id`, `delivery_id`, `event_id`,
`status`, `http_status`, `error`, `attempt` and `at`.

| Status      | Meaning                                                                                 |
| ----------- | --------------------------------------------------------------------------------------- |
| `delivered` | The receiver answered with a 2xx status.                                                |
| `failed`    | The attempt failed. Parley retries it.                                                  |
| `dead`      | The last retry failed.                                                                  |
| `skipped`   | Parley sent nothing, for example because the webhook is paused or the event is too old. |

Query parameters:

- `status`: only attempts with this status.
- `before`: an entry `id`. The log starts after it.
- `limit`: 1 to 200. The default is 50.

## Resend a delivery

```sh
curl -s -X POST "$PARLEY_URL/v1/webhooks/<webhook id>/deliveries/<delivery id>/resend" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN"
```

Parley sends the event of that delivery again, with the same delivery ID. The resend has its own retries. Each
resend writes a `webhook.resend` row to the audit log.

## Dead deliveries in QueueBox

Parley hands each delivery to QueueBox. QueueBox calls Parley back to run it. When QueueBox cannot reach Parley, the
row becomes dead in QueueBox. No webhook call happens. This is an operator problem, not a receiver problem.

These routes need an instance access token with the `admin` scope.

1. Count the dead rows:

   ```sh
   curl -s "$PARLEY_URL/v1/admin/deliveries/dead" \
     -H "Authorization: Bearer $PARLEY_TOKEN"
   ```

   `dead` above 0 needs action. Read the logs of the deliver endpoint on the nodes and fix the cause.

2. Ask QueueBox to deliver the rows again:

   ```sh
   curl -s -X POST "$PARLEY_URL/v1/admin/deliveries/replay" \
     -H "Authorization: Bearer $PARLEY_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"created_after": "2026-12-15T00:00:00Z"}'
   ```

   `ids` limits the replay to some outbox row IDs. The answer has `moved`, the number of rows that QueueBox moved.

The replay needs `PARLEY_QUEUEBOX_URL` and `PARLEY_QUEUEBOX_ADMIN_TOKEN` on the node. Without them, the route gets
`unavailable`.

## Problems

| Code                | When                                                             |
| ------------------- | ---------------------------------------------------------------- |
| `too_many_webhooks` | The app has the most webhooks that its limit allows.             |
| `validation_failed` | The URL, an event filter, `disclosure` or `status` is not valid. |
| `not_found`         | The webhook or the delivery does not exist.                      |
| `unavailable`       | QueueBox is not set or not reachable for a replay.               |

See [Problems](/reference/problems/) and [API](/reference/api/). To send events to a message broker for the whole
instance, see [Bridges](/guides/bridges/).
