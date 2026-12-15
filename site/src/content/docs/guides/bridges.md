---
title: Bridges
description: Send the events of every app to RabbitMQ, Kafka, NATS or an HTTP endpoint through QueueBox.
---

A bridge sends Parley events to a system of the operator: RabbitMQ, Kafka, NATS or an HTTP endpoint. A bridge works
for the whole instance, not for one app. QueueBox delivers the events. Parley only writes them to the QueueBox
outbox.

Use a webhook to send the events of one app to the backend of that app. See [Webhooks](/guides/webhooks/).

:::caution
A bridge event shows every person at `full`: the user ID, the name and the image. This is also true in policy
channels. Send bridge events only to systems that may hold this data.
:::

## How a bridge works

1. Parley reads each new event.
2. If the event type matches the instance setting `bridges.events`, Parley writes one row to the QueueBox outbox.
3. QueueBox sends each row on the topic `bridge.<event type>` to the destination of the `bridge.**` route.

Each row has these parts:

| Part    | Value                                                                                           |
| ------- | ----------------------------------------------------------------------------------------------- |
| Topic   | `bridge.` and the event type, for example `bridge.message.new`.                                 |
| Key     | `bridge:<app id>:<cid>` for a channel event. `bridge:<app id>:user:<user id>` for a user event. |
| Headers | `x-parley-app`: the app ID. `x-parley-event`: the event type. `traceparent` when tracing is on. |
| Payload | The event at `full`, with `event_id` and `app_id`.                                              |

An example payload:

```json
{
  "event_id": 18234,
  "app_id": "5d1c2b7e-3f0a-4f7e-9a51-0c2d8e7b6a10",
  "type": "message.new",
  "cid": "messaging:general",
  "seq": 57,
  "created_at": "2026-12-15T10:04:05.123456Z",
  "message": { "id": "…", "text": "hello", "user": { "id": "ana", "name": "Ana", "level": "full" } }
}
```

A bridge row is not signed. QueueBox authenticates to the destination with the settings of that destination.

The event types are the same as for webhooks. See the list in [Webhooks](/guides/webhooks/#event-filters).

## Set up a bridge

The QueueBox configuration of Parley is `deploy/queuebox.yml` for Compose and `deploy/k8s/base/queuebox.yml` for
Kubernetes. Both files hold a commented destination for each broker.

1. Open the QueueBox configuration.
2. Remove the comment marks of one destination: `bridge-rabbitmq`, `bridge-kafka`, `bridge-nats` or `bridge-http`.
3. Remove the comment marks of the `bridge.**` route. Set its destination to the destination of step 2:

   ```yaml
   routes:
     - topicPattern: "deliver.**"
       destination: parley-deliver
     - topicPattern: "bridge.**"
       destination: bridge-rabbitmq
   ```

   One row goes to one destination. Choose one destination for `bridge.**`.

4. Give QueueBox the variables that the destination uses, for example `BRIDGE_AMQP_URL` or `BRIDGE_HTTP_KEY`. Add
   them to the environment of the `queuebox` service. A variable name must not start with `QUEUEBOX_`.
5. Restart QueueBox:

   ```sh
   docker compose up -d --force-recreate queuebox
   ```

6. Set the event types in the instance setting `bridges.events`. See the next section.

### The destinations

RabbitMQ:

```yaml
bridge-rabbitmq:
  type: rabbitmq
  url: ${BRIDGE_AMQP_URL}
  exchange: parley.events
  exchangeType: topic
  routingKeyTemplate: "{{ topic }}"
  deliveryMode: persistent
  transform:
    expression: '{ "id": $messageId, "type": $substringAfter($topic, "bridge."), "occurredAt": $timestamp, "data": $ }'
    onError: Dead
```

For the default vhost, write the URL as `amqp://user:pass@host:5672/%2F`. A bare trailing `/` names the vhost `""`.

Kafka:

```yaml
bridge-kafka:
  type: kafka
  bootstrapServers: kafka:9092
  topic: parley.events
  keyTemplate: "{{ key }}"
  timeoutMs: 30000
  transform:
    expression: '{ "id": $messageId, "type": $substringAfter($topic, "bridge."), "data": $ }'
```

The Kafka key is the row key, so the events of one channel have the same key.

NATS:

```yaml
bridge-nats:
  type: nats
  servers: nats://nats:4222
  subject: "parley.{{ topic }}"
  jetStream: true
```

With `jetStream: true`, a JetStream stream must cover the subjects `parley.>`.

HTTP:

```yaml
bridge-http:
  type: http
  baseUrl: https://hooks.example.com
  path: /parley
  timeoutMs: 10000
  auth:
    type: header
    headerName: X-Api-Key
    headerValue: ${BRIDGE_HTTP_KEY}
  transform:
    expression: '{ "id": $messageId, "type": $substringAfter($topic, "bridge."), "data": $ }'
```

A `transform` is a JSONata expression. QueueBox applies it to the row before it sends the row. Remove `transform` to
send the payload as Parley wrote it.

## Choose the event types

The instance setting `bridges.events` lists event types or patterns, for example `message.*`. An empty list writes
no bridge rows. This is the default.

The setting needs an instance admin: a dashboard session, or an instance access token with the `admin` scope.

```sh
curl -s -X PATCH "$PARLEY_URL/v1/admin/settings" \
  -H "Authorization: Bearer $PARLEY_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"bridges": {"events": ["message.*", "channel.created", "member.added"]}}'
```

The value replaces the old list. Parley refuses an entry that matches no event type. The answer holds the settings
and their new `revision`.

With the CLI, after `parley login`:

```sh
parley api PATCH /v1/admin/settings --data '{"bridges": {"events": ["message.*"]}}'
```

Read the current settings with `GET /v1/admin/settings`.

## Retries and failures

QueueBox retries a row that fails. The wait doubles with each attempt, from 1 second up to 60 seconds. A Parley row
allows at most 1,000 attempts. Then QueueBox marks the row dead.

Without a `bridge.**` route, QueueBox marks each bridge row dead. Set `bridges.events` only after you add the route.

The QueueBox retention setting `retention.outbox.maxAge` removes outbox rows after 7 days.

See [Operate](/guides/operate/) to run and check an instance.
