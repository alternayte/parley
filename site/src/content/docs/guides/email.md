---
title: Email digests
description: Set the SMTP server of the instance or of one app, test it, and control the email digests of unread messages.
---

Parley sends an email digest to a user who has unread messages and is offline. The digest lists the channels with unread
messages. Parley sends it through SMTP.

## SMTP settings

There are two levels of SMTP settings:

- The **instance** settings apply to every app. An instance admin sets them.
- An **app** override applies to one app. It replaces the instance settings for that app.

A digest uses the app override when the app has one, else the instance settings. If neither exists, the digest fails and the
delivery log shows "no SMTP settings are set for the app or the instance".

| Field              | Meaning                                                                                                                |
| ------------------ | ---------------------------------------------------------------------------------------------------------------------- |
| `host`             | The SMTP server: a host name or an IP address. Required the first time.                                                |
| `port`             | Default 587 for `starttls`, 465 for `tls`, 25 for `none`.                                                              |
| `username`         | The login name. Leave it out for a server without login.                                                               |
| `password`         | Write only. A password needs a username.                                                                               |
| `tls`              | `starttls` (STARTTLS is required), `tls` (TLS from the first byte) or `none` (a local relay only). Default `starttls`. |
| `from`             | The sender, such as `Acme <chat@acme.test>`. Required the first time.                                                  |
| `digest_delay_min` | Minutes that a message waits unread before a digest: 1 to 1440. Default 30.                                            |

A change keeps the fields that the body leaves out. A change clears the last test result. The API never returns the password; the
view has `password_set` instead.

### Set the instance settings

In the dashboard:

1. Open **Instance**.
2. Go to **Email (SMTP)**.
3. Fill in the fields. Click **Save SMTP settings**.
4. Type an address in **Send a test email to**. Click **Send test email**.

Through the API, an instance admin uses `/v1/admin/email-settings` with a dashboard session or an instance access token:

```sh
curl -X PUT http://localhost:8080/v1/admin/email-settings \
  -H "Authorization: Bearer $ACCESS_TOKEN" -H "Content-Type: application/json" \
  -d '{"host": "smtp.acme.test", "username": "parley", "password": "...", "from": "Acme <chat@acme.test>"}'
```

### Set an app override

In the dashboard:

1. Open the app.
2. Open **Push and email**.
3. Go to **Email (SMTP)**.
4. Fill in the fields. Click **Save SMTP settings**.
5. Send a test email.

Through the API, use `/v1/email-settings` with a server token:

```sh
curl -X PUT http://localhost:8080/v1/email-settings \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"host": "smtp.mail.acme.test", "port": 465, "tls": "tls", "username": "chat", "password": "...",
       "from": "Acme Chat <chat@acme.test>", "digest_delay_min": 15}'
```

The host of an app override must pass the outbound guard. Parley refuses a private, loopback or metadata address. Parley also
connects to an app override only through the guard. The instance settings have no such check, because the operator sets them.

### Routes

| Route                                | Caller         | Action                                        |
| ------------------------------------ | -------------- | --------------------------------------------- |
| `GET /v1/email-settings`             | Server token   | Read the app override.                        |
| `PUT /v1/email-settings`             | Server token   | Create or change the app override.            |
| `DELETE /v1/email-settings`          | Server token   | Delete the app override.                      |
| `POST /v1/email-settings/test`       | Server token   | Send a test email with the app override.      |
| `GET /v1/admin/email-settings`       | Instance admin | Read the instance settings.                   |
| `PUT /v1/admin/email-settings`       | Instance admin | Create or change the instance settings.       |
| `DELETE /v1/admin/email-settings`    | Instance admin | Delete the instance settings.                 |
| `POST /v1/admin/email-settings/test` | Instance admin | Send a test email with the instance settings. |

A `GET` or a `DELETE` on settings that do not exist fails with `not_found`.

## Test the settings

The test route sends one email with the subject "Parley test email" to the address in `to`.

```sh
curl -X POST http://localhost:8080/v1/email-settings/test \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"to": "ana@acme.test"}'
```

The answer has `ok`, `error` and `next_action`:

```json
{
  "ok": false,
  "devices": 0,
  "error": "SMTP server smtp.acme.test:587: 535 authentication failed",
  "next_action": "Check the SMTP username and password, then save them again."
}
```

Parley stores the result in `tested_at` and `test_result`. Do the step in `next_action`, then test again.

`parley doctor` also checks the instance settings. It connects, starts TLS and logs in. It sends no email. A private certificate
authority goes in `PARLEY_EXTRA_CA_FILE`. See [operate](/guides/operate/).

## Digests

A user gets a digest when all of these are true:

- The user has an email address. Set it in the `email` field of `POST /v1/users` or `PATCH /v1/users/{user_id}`.
- A new message for the user arrived while the user had no open WebSocket. The rules of [push](/guides/push/#who-gets-a-push)
  apply: the notify level, mutes and blocks.
- The message stayed unread for the digest delay. If the user opens a WebSocket first, Parley cancels the digest.
- The user got no digest in the last hour.
- The user is not deleted or deactivated.
- The user has not turned email off for the `messages` category.

Parley checks for due digests once a minute.

A digest shows up to 10 channels with unread messages, newest first. For each channel it shows the unread count and up to 3 of the
newest unread messages. The channel type sets what a line shows with `push_content_mode`: `full` shows the sender and the text,
`sender_only` shows the sender and "New message", and `hidden` shows no lines. Senders go through the
[disclosure level](/guides/disclosure/) of the recipient.

### Digest delay

`digest_delay_min` sets the delay. Parley uses the first value that exists:

1. The `digest_delay_min` of the app override.
2. The `digest_delay_min` of the instance settings.
3. 30 minutes.

### Email modes

The `email_mode` setting of the app chooses who sends the digest. Change it on the app **Overview** page in **Settings**, or with
`PATCH /v1/apps/{app_id}/settings`.

| Mode       | Effect                                                                                                                                                   |
| ---------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `builtin`  | Parley sends the digest through SMTP. This is the default.                                                                                               |
| `delegate` | Parley sends a `notification.email_requested` event to your [webhooks](/guides/webhooks/) and [bridges](/guides/bridges/). Your backend sends the email. |
| `off`      | No digest.                                                                                                                                               |

### Failures and retries

A temporary SMTP failure is tried again after 1 minute, 5 minutes, 30 minutes, 2 hours, 6 hours, 12 hours and 24 hours. A permanent
failure (an SMTP 5xx answer) is dead at once. The delivery log has one line for each attempt.

## Unsubscribe

Each digest has an unsubscribe link and the headers of RFC 8058 one-click unsubscribe. The link holds a signed token that names the
app and the user.

- The link in the body opens `/email/unsubscribe?token=...` on the public URL. The page shows one button. Opening the page changes
  nothing, so a link scanner in a mail system does not unsubscribe the user. The button turns digests off.
- The `List-Unsubscribe` header points to `POST /v1/email/unsubscribe?token=...`. A mail client sends this request when the user
  clicks unsubscribe. The route needs no other authentication.

Both turn email off for the `messages` category of the user. The user turns digests on again with
`PUT /v1/notification-preferences`:

```json
{ "preferences": [{ "category": "messages", "in_app": true, "push": true, "email": true }] }
```

A token that does not verify fails with `validation_failed`. `PARLEY_PUBLIC_URL` sets the host of both links. See
[configuration](/guides/configuration/).

## Problems

| Code                | Cause                                                                                           |
| ------------------- | ----------------------------------------------------------------------------------------------- |
| `validation_failed` | A field breaks a rule, the host fails the outbound guard, or an unsubscribe token is not valid. |
| `not_found`         | No SMTP settings exist at this level.                                                           |

See [problems](/reference/problems/).
