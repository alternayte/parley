---
title: Migrate from Stream Chat
description: Map Stream Chat concepts, tokens, webhooks and message fields to Parley, and move your data.
---

This page maps the concepts of Stream Chat to the concepts and API calls of Parley. It does not compare the two products.
Each Parley call on this page is in the [API reference](/reference/api/).

## Concepts

| Stream Chat                                   | Parley                                                                 |
| --------------------------------------------- | ---------------------------------------------------------------------- |
| App, with an API key and an API secret        | App, with an API key and one or two app secrets                        |
| User                                          | User, with a string ID that you choose                                 |
| User role (`user`, `moderator`, `admin`)      | User `role`: `user`, `moderator` or `admin`                            |
| Channel type                                  | Channel type                                                           |
| Channel, addressed by `type:id`               | Channel, addressed by its cid `type:id`                                |
| Distinct channel (members and no ID)          | Distinct channel: create a channel with `members` and no `id`          |
| Member, with a channel role                   | Member, with `channel_role`: `member`, `moderator` or `owner`          |
| Permissions of a channel type                 | `grants` in the channel type config                                    |
| Server-side token and user token              | Server token and user token                                            |
| Webhook                                       | Webhook. An app can have up to 10, each with its own secret and events |
| Before-message-send hook                      | The before-send hook of a channel type                                 |
| Custom fields on users, channels and messages | The `custom` JSON object on users, channels and messages               |

Parley has one more concept on members: the [disclosure level](/guides/disclosure/). It decides what a member sees of
another person. A channel type without a policy template shows every member at full, so you can ignore disclosure for a first migration.

## Tokens

A Parley token is a JWT signed with HS256 and an app secret. The claims are close to the Stream claims:

| Token        | Claims                      |
| ------------ | --------------------------- |
| User token   | `user_id`, `iat`, and `exp` |
| Server token | `server: true` and `iat`    |

Differences:

- Parley needs `iat` in a user token.
- By default an app needs `exp` in a user token, and a user token lives at most 30 days. If your tokens have no expiry,
  change the app settings `require_token_expiry` and `max_user_token_ttl_s`, or give the tokens an expiry.
- Each request sends the token in `Authorization: Bearer <token>` and the API key in the `Parley-Api-Key` header.
- To make the tokens of one user invalid, call `POST /v1/users/{user_id}/revoke-tokens`.
- To accept tokens from your own identity provider, set `jwks` in the app settings.

The server SDKs make both tokens: `createUserToken` and `createServerToken` in `@parley/server`, `CreateUserToken` and
`CreateServerToken` in the Go SDK, and `ParleyTokens` in the .NET SDK.

## Users

| Stream Chat               | Parley                                                         |
| ------------------------- | -------------------------------------------------------------- |
| Upsert users              | `POST /v1/users`, up to 100 users in one call                  |
| Partial update of a user  | `PATCH /v1/users/{user_id}`                                    |
| Query users               | `GET /v1/users` with `q`                                       |
| Deactivate and reactivate | `POST /v1/users/{user_id}/deactivate` and `/reactivate`        |
| Delete a user             | `DELETE /v1/users/{user_id}` with `mode` `hard` or `anonymize` |
| Export a user             | `GET /v1/users/{user_id}/export`                               |
| Invisible user            | The `invisible` field of the user                              |

A Parley user has these fields: `id`, `name`, `image`, `role`, `email`, `locale`, `invisible` and `custom`. Put every
other Stream user field into `custom`. `custom` is a JSON object of at most 5 KB.

A user ID is 1 to 255 characters with no control characters.

## Channel types

Parley makes one channel type, `messaging`, in each new app. Create the other types that you use.

```sh
curl -X POST http://localhost:8080/v1/channel-types \
  -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Parley-Api-Key: $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name":"team","config":{"max_members":500}}'
```

A type name matches `^[a-z0-9_-]{1,64}$`. Keys that you leave out of `config` take the defaults. To read the defaults,
call `GET /v1/channel-types-defaults`.

| Stream Chat setting                                                                              | Parley config key                                                                                                         |
| ------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------- |
| Reactions, replies, uploads, typing events, read events, presence, search, URL enrichment, mutes | `features`: `reactions`, `threads`, `uploads`, `typing`, `read_receipts`, `presence`, `search`, `url_enrichment`, `mutes` |
| Max message length                                                                               | `max_message_length`                                                                                                      |
| Uploads: size and allowed types                                                                  | `max_file_size`, `allowed_mime_types`                                                                                     |
| Blocklist                                                                                        | `blocklists`, each with `name` and `action` `block`, `flag` or `mask`                                                     |
| Permissions                                                                                      | `grants`                                                                                                                  |
| Push notification template                                                                       | `push_template`, `push_content_mode`                                                                                      |
| Slow mode                                                                                        | `slow_mode_default_s`                                                                                                     |

`grants` maps a role to a list of actions. The roles are `channel:member`, `channel:moderator`, `channel:owner`,
`app:user`, `app:moderator` and `app:admin`. Actions include `read_channel`, `send_message`, `update_own_message`,
`delete_any_message`, `add_reaction`, `upload_file`, `add_members`, `freeze_channel` and `ban_user`. The OpenAPI
document lists every action.

Parley also has keys with no Stream equivalent: `max_members`, `retention_days`, `archive_after_days`,
`client_can_create` and `distinct_allowed`.

You can also keep channel types in a `parley.yaml` file and apply it with `parley apply`. See
[configuration](/guides/configuration/).

## Channels and members

| Stream Chat             | Parley                                                                                             |
| ----------------------- | -------------------------------------------------------------------------------------------------- |
| Create or get a channel | `POST /v1/channels` with `type`, `id`, `name`, `image`, `custom`, `members`                        |
| Query channels          | `GET /v1/channels` with `type`, `cid`, `member`, `has_unread`, `custom`, `sort`, `limit`, `cursor` |
| Update a channel        | `PATCH /v1/channels/{type}/{id}`                                                                   |
| Delete a channel        | `DELETE /v1/channels/{type}/{id}`                                                                  |
| Truncate                | `POST /v1/channels/{type}/{id}/truncate`                                                           |
| Freeze                  | `PATCH /v1/channels/{type}/{id}` with `frozen: true`                                               |
| Slow mode (cooldown)    | `PATCH /v1/channels/{type}/{id}` with `slow_mode_s`                                                |
| Hide and show           | `POST /v1/channels/{type}/{id}/hide` and `/show`                                                   |
| Add and remove members  | `POST /v1/channels/{type}/{id}/members` and `DELETE .../members/{user_id}`                         |
| Change a member role    | `PATCH /v1/channels/{type}/{id}/members/{user_id}`                                                 |
| Mark read               | `POST /v1/channels/{type}/{id}/read`                                                               |
| Unread counts           | `GET /v1/inbox`, and `unread_count` in the membership of each channel                              |
| Channel mute            | `POST /v1/mutes`, or `PUT /v1/channels/{type}/{id}/notify-level` with `all`, `mentions` or `none`  |

A channel ID matches `^[a-zA-Z0-9_-]{1,64}$`. Stream IDs with other characters need a new ID. Keep a map from the old
cid to the new cid. For a distinct channel, leave out `id`: Parley finds or makes the one channel of that member set.

A member in `members` has `user_id` and an optional `channel_role`.

## Messages

| Stream Chat field          | Parley field                                                                                 |
| -------------------------- | -------------------------------------------------------------------------------------------- |
| `id`                       | `id` is a UUID that Parley sets. Send your own ID as `client_msg_id`.                        |
| `text`                     | `text`                                                                                       |
| `user` / `user_id`         | `user_id` in the send, with a server token. `user` in the answer.                            |
| `type`                     | `type`: `regular`, `reply`, `system` or `deleted`. Send `system: true` for a system message. |
| `attachments`              | `attachments`: each item has an `upload_id` of this channel, or a `url`                      |
| `mentioned_users`          | `mentions` in the send, `mentioned_users` in the answer                                      |
| `parent_id`                | `parent_id`                                                                                  |
| `show_in_channel`          | `show_in_channel`                                                                            |
| `quoted_message_id`        | `quoted_message_id`                                                                          |
| `silent`                   | `silent`                                                                                     |
| `reply_count`              | `reply_count`                                                                                |
| `reaction_counts`          | `reaction_counts`                                                                            |
| `own_reactions`            | `own_reactions`                                                                              |
| Custom fields              | `custom`                                                                                     |
| `created_at`, `updated_at` | `created_at`, `updated_at`, set by Parley                                                    |

Each message also has `seq`, its position in the channel. History pages use `seq`: `GET
/v1/channels/{type}/{id}/messages` with `before`, `after` or `around`.

| Stream Chat call  | Parley                                                                            |
| ----------------- | --------------------------------------------------------------------------------- |
| Send a message    | `POST /v1/channels/{type}/{id}/messages`                                          |
| Update a message  | `PATCH /v1/messages/{message_id}`                                                 |
| Delete a message  | `DELETE /v1/messages/{message_id}`, with `hard=true` for a hard delete            |
| Get replies       | `GET /v1/messages/{message_id}/replies`                                           |
| Send a reaction   | `POST /v1/messages/{message_id}/reactions` with `type`, `score`, `enforce_unique` |
| Delete a reaction | `DELETE /v1/messages/{message_id}/reactions?type=...`                             |
| Search            | `GET /v1/search`                                                                  |
| Upload a file     | `POST /v1/channels/{type}/{id}/uploads`                                           |

Parley has no pinned messages.

## Moderation

| Stream Chat    | Parley                                                                                |
| -------------- | ------------------------------------------------------------------------------------- |
| Ban and unban  | `POST /v1/bans` and `DELETE /v1/bans`, with an optional `cid`                         |
| Mute a user    | `POST /v1/mutes`                                                                      |
| Block a user   | `POST /v1/blocks`                                                                     |
| Flag a message | `POST /v1/flags`; review with `GET /v1/flags` and `POST /v1/flags/{flag_id}/decision` |
| Blocklists     | `PUT /v1/blocklists/{name}`, then name it in `blocklists` of a channel type           |

## Webhooks

1. Create a webhook with `POST /v1/webhooks`. Give `url` and, if you want fewer events, `events`.
2. Store `secret` from the answer. Parley shows it once.
3. Check `X-Parley-Signature` and `X-Parley-Timestamp` on each delivery with that secret. The server SDKs have
   `verifyWebhook`, `VerifyWebhook` and `ParleyWebhooks.Verify`.

A webhook in Parley does not use the app secret. It has its own secret.

`events` takes event types or patterns, for example `message.*`. Parley event types include `message.new`,
`message.updated`, `message.deleted`, `message.read`, `reaction.new`, `reaction.deleted`, `channel.created`,
`channel.updated`, `channel.deleted`, `channel.truncated`, `member.added`, `member.removed`, `member.updated`,
`user.updated`, `user.banned`, `user.unbanned`, `user.deleted`, `flag.new` and `report.new`.

To check or change a message before Parley stores it, set the before-send hook of the channel type with `PUT
/v1/channel-types/{name}/hook`.

See [webhooks](/guides/webhooks/) for the payload and the retries.

## Push

| Stream Chat                     | Parley                                           |
| ------------------------------- | ------------------------------------------------ |
| Push providers (APNs, Firebase) | `POST /v1/push-providers`: APNs, FCM or Web Push |
| Add a device                    | `POST /v1/devices` with a user token             |

See [push](/guides/push/).

## Clients

Replace the Stream client with `@parley/client`, or with `@parley/react` in a React app. The client connects to
`/v1/connect` over WebSocket. It gets a user token from your `tokenProvider` function. See the
[React example](/examples/react/).

## Move the data

Move the data in this order. Each step needs the step before it.

1. Create the app in the dashboard. Copy the API key and the app secret.
2. Create the channel types with `POST /v1/channel-types` or `parley apply`.
3. Upsert the users with `POST /v1/users`, 100 users in each call.
4. Create the channels with `POST /v1/channels`. Give `id` and `members`.
5. Send the history with `POST /v1/channels/{type}/{id}/messages` and a server token. Give `user_id` for each message.
   Send the messages of a channel from oldest to newest.
6. Create the webhooks and the push providers.
7. Change your backend to make Parley tokens. Change your apps to use the Parley client.

Send an `Idempotency-Key` with each `POST`, for example the Stream message ID. If the import stops, run it again within 24 hours:
a repeat with the same key and body gets the stored answer and makes no copy.

Parley sets `created_at` when it stores a message. The API has no field to set an older time. Put the Stream
`created_at` in `custom` if your app must show it.

To load many records from a queue in place of HTTP calls, see [ingest](/guides/ingest/).
