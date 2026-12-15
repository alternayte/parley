---
title: Ingest
description: Send commands into Parley through the QueueBox inbox, with one run per command and order per app.
---

Ingest lets an operator system send commands to Parley through QueueBox. A command can upsert a user, create a
channel, send a message, set a legal hold and more. Each command runs once, with the rules of a server token. The
commands of one app run one at a time, in the order that QueueBox received them.

Use ingest when a system of the operator writes to Parley in bulk, or when it must not lose a command while Parley is
down. For calls from the backend of one app, use the REST API. See [API](/reference/api/).

## How ingest works

1. A sender posts a command to `POST /inbox/parley` on QueueBox.
2. QueueBox stores the command in its inbox. It does not store a second command with the same `id`.
3. A Parley node with the role `worker` or `all` pulls the command from the inbox source `parley-ingest`.
4. Parley checks that the app is in the instance setting `ingest.apps`.
5. Parley records the command `id` and runs the command in one transaction. A command that arrives again after a
   crash does nothing.

## Turn on ingest for an app

The instance setting `ingest.apps` lists the app IDs that ingest commands may act on. An empty list turns ingest off.
This is the default.

The setting needs an instance admin: a dashboard session, or an instance access token with the `admin` scope.

```sh
curl -s -X PATCH "$PARLEY_URL/v1/admin/settings" \
  -H "Authorization: Bearer $PARLEY_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"ingest": {"apps": ["5d1c2b7e-3f0a-4f7e-9a51-0c2d8e7b6a10"]}}'
```

The value replaces the old list. Give every app that may use ingest.

With the CLI, after `parley login`:

```sh
parley api PATCH /v1/admin/settings --data '{"ingest": {"apps": ["5d1c2b7e-3f0a-4f7e-9a51-0c2d8e7b6a10"]}}'
```

## Send a command

QueueBox serves the inbox on its HTTP port, `8080`. The request needs the ingest token in a bearer header. QueueBox
reads the token from `PARLEY_INGEST_TOKEN`. In the Compose stack, the token is in the file `/secrets/ingest_token`:

```sh
docker compose exec parley cat /secrets/ingest_token
```

The Compose stack does not publish the QueueBox ports on the host. Run the sender in the Compose network, or publish
port `8080` of the `queuebox` service.

```sh
curl -s -X POST "$QUEUEBOX_URL/inbox/parley" \
  -H "Authorization: Bearer $PARLEY_INGEST_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "id": "5d1c2b7e-3f0a-4f7e-9a51-0c2d8e7b6a10:order-4711-note",
    "app_id": "5d1c2b7e-3f0a-4f7e-9a51-0c2d8e7b6a10",
    "type": "message.send",
    "data": {"cid": "messaging:order-4711", "user_id": "ana", "text": "Your order has shipped."}
  }'
```

QueueBox answers `202` for a new command. It answers `200` for a command whose `id` it has already.

The body of a command has these fields:

| Field    | Value                                                                             |
| -------- | --------------------------------------------------------------------------------- |
| `id`     | The app ID, a colon and a key that you choose. At most 255 characters.            |
| `app_id` | The app ID. It must be the same as the start of `id`.                             |
| `type`   | The command type.                                                                 |
| `data`   | The data of the command type. Parley refuses a field that the type does not have. |

The JSON Schemas of the command and of each data type are at `$PARLEY_URL/v1/schemas/IngestCommand.json`,
`$PARLEY_URL/v1/schemas/IngestMessage.json` and so on.

## Command types

| Type                  | Data                                                                                                                                 |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| `user.upsert`         | `id`, and optional `name`, `image`, `role`, `custom`, `email`, `locale`.                                                             |
| `user.deactivate`     | `id`.                                                                                                                                |
| `channel.upsert`      | `type`, `id`, and optional `name`, `image`, `custom`, `members`. Each member has `user_id`, and optional `channel_role` and `party`. |
| `member.add`          | `cid`, `user_id`, and optional `channel_role` and `party`.                                                                           |
| `member.remove`       | `cid`, `user_id`.                                                                                                                    |
| `member.set_party`    | `cid`, `user_id`, `party`.                                                                                                           |
| `channel.stage`       | `cid`, `stage`.                                                                                                                      |
| `message.send`        | `cid`, `user_id`, `text`, and optional `attachments`, `custom`, `client_msg_id`, `silent`.                                           |
| `notification.create` | `user_ids`, `category`, `title`, and optional `body`, `url`, `data`, `group_key`, `expires_at`.                                      |
| `legal_hold.set`      | `cid` or `user_id`, not both, and optional `reason` and `reason_code`.                                                               |
| `legal_hold.release`  | `cid` or `user_id`, not both, and optional `reason` and `reason_code`.                                                               |

A `cid` has the form `<type>:<id>`.

Some rules of the command types:

- `channel.upsert` creates the channel if it does not exist. If it exists, the command updates `name`, `image` and
  `custom`, and adds the members that are not in the channel. It removes no member.
- `message.send` with `user_id` set to `null`, or without `user_id`, sends a system message.
- `attachments` in `message.send` holds external `http` or `https` URLs.
- `legal_hold.release` runs the erasures that waited for the hold.

Each command follows the same rules as the server API with a server token. For example, a party move that lowers
disclosure fails in the same way. The audit log names the actor `ingest`.

## Idempotency

The `id` of a command is its idempotency key. Two apps never share an `id`, because the `id` starts with the app ID.

- QueueBox does not store a second command with an `id` that its inbox has. It answers `200`. QueueBox keeps inbox
  rows for 7 days (`retention.inbox.maxAge`).
- Parley records the `id` in the transaction of the command. If QueueBox delivers the command again, for example
  after a crash, Parley does nothing.

Use one key for one action. Build the key from your own data, for example `order-4711-note`. Then a retry of the
sender sends the same key.

## Order

QueueBox groups commands by `app_id`. The commands of one app run one at a time, in order. Commands of different
apps run in parallel.

## Failures

Parley marks a command dead, with a reason, when no retry can fix it:

- The body is not JSON of the form `{id, app_id, type, data}`.
- `app_id` is not an app ID, or `id` does not start with `app_id` and a colon.
- The command type is not known.
- The app is not in `ingest.apps`.
- `data` does not match the command type.
- The server API refuses the command with a 4xx problem, for example `not_found`. The reason holds the problem
  detail and its code.

Parley retries every other failure, for example a database failure. The wait doubles with each attempt, from 1 second
up to 5 minutes. After 5 attempts, the command is dead.

The state of each command is in the QueueBox inbox table. With a database connection:

```sql
SELECT state, last_error
FROM queuebox.inbox
WHERE source = 'parley-ingest'
  AND idempotency_key = '5d1c2b7e-3f0a-4f7e-9a51-0c2d8e7b6a10:order-4711-note';
```

`state` is `processed` for a command that ran, and `dead` for a command that failed. `last_error` holds the reason.

## Configuration in QueueBox

`deploy/queuebox.yml` declares the source:

```yaml
sources:
  parley-ingest:
    type: http
    path: /parley
    idempotencyKeyPath: $.id
    aggregateIdPath: $.app_id
    eventTypePath: $.type
    consumption: pull
    auth:
      type: bearer
      token: ${PARLEY_INGEST_TOKEN}
```

The inbox accepts a body of at most 1 MiB (`inbox.maxBodyBytes`).

See [Bridges](/guides/bridges/) to send events out of Parley through QueueBox.
