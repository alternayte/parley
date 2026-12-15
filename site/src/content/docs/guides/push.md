---
title: Push notifications
description: Set up APNs, FCM and Web Push for an app, register devices, and control which messages push to whom.
---

Parley sends a push to the devices of a member who is offline when a new message or a notification arrives. Each app has its own
push providers: APNs for iOS, FCM for Android, and Web Push for browsers. Parley keeps the credentials and the device tokens
encrypted.

## Add a push provider

A provider holds the credentials of one push service. Add it in the dashboard or through the API.

In the dashboard:

1. Open the app.
2. Open **Push and email**.
3. In **Add a provider**, choose APNs (iOS), FCM (Android) or Web Push (browsers).
4. Fill in the fields. Click **Add provider**.
5. Click **Test provider**.

Through the API, send `POST /v1/push-providers` with a server token. The body has `kind` (`apns`, `fcm` or `webpush`) and the
settings of that kind. `GET /v1/push-providers` lists the providers. `PATCH /v1/push-providers/{provider_id}` changes one; fields
that the body leaves out keep their value. `DELETE /v1/push-providers/{provider_id}` deletes one.

The API never returns the credentials. A change clears the last test result.

### APNs

APNs uses token authentication with a `.p8` key from the Apple developer account.

| Field              | Meaning                                                                                            |
| ------------------ | -------------------------------------------------------------------------------------------------- |
| `apns.key_p8`      | The whole `.p8` file, with its BEGIN and END lines. Write only.                                    |
| `apns.key_id`      | The ID of the `.p8` key: 10 characters.                                                            |
| `apns.team_id`     | The ID of the Apple developer team: 10 characters.                                                 |
| `apns.bundle_id`   | The bundle ID of the iOS app.                                                                      |
| `apns.environment` | `sandbox` for development builds, `production` for App Store and TestFlight. Default `production`. |

```sh
curl -X POST http://localhost:8080/v1/push-providers \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"kind": "apns", "apns": {"key_p8": "-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----",
       "key_id": "ABC123DEFG", "team_id": "TEAM123456", "bundle_id": "com.acme.chat", "environment": "sandbox"}}'
```

### FCM

FCM uses the HTTP v1 API with a Google service account.

1. In the Google Cloud console, make a key for a service account of the Firebase project.
2. Give the service account the Firebase Cloud Messaging role.
3. Put the whole JSON key file in `fcm.service_account`.

```sh
curl -X POST http://localhost:8080/v1/push-providers \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d "{\"kind\": \"fcm\", \"fcm\": {\"service_account\": $(cat service-account.json)}}"
```

The key file must have `type` set to `service_account`, and `project_id`, `client_email` and `private_key`. The provider view shows
`project_id` and `client_email`.

### Web Push

Parley makes the VAPID key pair when you add a Web Push provider. You give only a contact.

| Field             | Meaning                                                                         |
| ----------------- | ------------------------------------------------------------------------------- |
| `webpush.subject` | A `mailto:` or `https:` URL where push services can reach the owner of the app. |

```sh
curl -X POST http://localhost:8080/v1/push-providers \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"kind": "webpush", "webpush": {"subject": "mailto:ops@acme.test"}}'
```

The provider view has `public_key`. A browser subscribes with this key. A client can also read it with
`GET /v1/push/webpush-key`.

### More than one provider of a kind

A provider has a `name`. The default name is `default`. A name has 1 to 64 characters of `a-z`, `0-9`, `_` and `-`. An app can
have one provider for each kind and name, for example two APNs providers for two iOS apps.

A device picks its provider by name. Parley uses this order:

1. The provider that the device names in `provider_name`.
2. If the device names none: the provider named `default`.
3. If the device names none and there is no `default`: the only provider of that kind.

If no provider matches, Parley skips the device and writes a `skipped` line in the delivery log.

## Test a provider

The test answers with `ok`, `devices`, `error` and `next_action`. Parley stores the result in `tested_at` and `test_result` of the
provider.

- Without a user, the test checks only the credentials. For APNs it sends to a token that cannot exist. For FCM it gets an access
  token and does a validate-only send. For Web Push it checks the stored keys offline. No phone gets a push.
- With a user, the test sends a push with the title "Parley test" to each device of that user that uses this provider.

In the dashboard, type a user ID in **Send a test push to the devices of this user ID**, or leave it empty. Click **Test provider**.

Through the API:

```sh
curl -X POST http://localhost:8080/v1/push-providers/$PROVIDER_ID/test \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"user_id": "ana"}'
```

```json
{
  "ok": false,
  "devices": 1,
  "error": "APNs answered 400 BadDeviceToken",
  "next_action": "Check that bundle_id is the bundle ID of the app and that environment matches the build (sandbox or production)."
}
```

Do the step in `next_action`, then test again.

## Register devices

A client registers its device with a user token. Send `POST /v1/devices`.

| Field           | Meaning                                                                         |
| --------------- | ------------------------------------------------------------------------------- |
| `kind`          | `apns`, `fcm` or `webpush`.                                                     |
| `token`         | APNs and FCM: the device token or the registration token.                       |
| `subscription`  | Web Push: the value of `PushSubscription.toJSON()`, with `endpoint` and `keys`. |
| `provider_name` | The provider to use when the app has more than one of this kind.                |

```sh
curl -X POST http://localhost:8080/v1/devices \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $USER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"kind": "fcm", "token": "dXN0b2tlbi1mb3ItYmVu..."}'
```

The answer has `id`, `kind`, `token_last4`, `provider_name` and `created_at`. Parley never returns the full token.

- A user has at most 25 devices. The app limit `devices_per_user` (1 to 25) can make the number smaller. Above that, the request fails with `too_many_devices`. Remove a device that the user no longer
  uses.
- A token that the app already knows moves to the caller. When ben signs in on the phone of ana, the phone pushes to ben only.
- `GET /v1/devices` lists the devices of the caller.
- `DELETE /v1/devices/{device_id}` removes a device. Call it when the user signs out.
- Parley removes a device when the push service says that its token is no longer valid.

`@parley/client` has the same calls: `registerDevice`, `listDevices`, `removeDevice` and `webPushKey`.

```ts
const key = await client.webPushKey();
const registration = await navigator.serviceWorker.ready;
const sub = await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
await client.registerDevice({ kind: "webpush", subscription: sub.toJSON() });
```

## Who gets a push

For a new message, a member gets a push only when all of these are true:

- The member can see the message: the member has not left, is not banned, and is in the audience of the message.
- The member is not the sender.
- The member has no open WebSocket on any node.
- The member has not muted the channel.
- The member has not muted the sender. In a policy channel this applies only when the member sees the sender in full.
- The member has not blocked the sender.
- The notify level of the member in the channel matches the message.
- The member has not turned push off for the `messages` category.
- The member has at least one device.

A message with `silent` set gives no push.

For a notification from `POST /v1/notifications`, the recipient gets a push when the recipient is offline, has push on for the
category of the notification, and has a device.

### Notify levels

Each member sets the notify level of a channel with `PUT /v1/channels/{type}/{id}/notify-level` and a user token:

| Level      | Push                                                                  |
| ---------- | --------------------------------------------------------------------- |
| `all`      | Every new message.                                                    |
| `mentions` | Only messages that mention the member.                                |
| `none`     | No push. A new message in the channel does not start an email digest. |

```sh
curl -X PUT http://localhost:8080/v1/channels/messaging/general/notify-level \
  -H "Parley-Api-Key: $API_KEY" -H "Authorization: Bearer $USER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"level": "mentions"}'
```

### Notification preferences

A user turns push, email and in-app delivery on or off for each category with `PUT /v1/notification-preferences`. The category
`messages` controls chat messages. Other categories are the ones that your backend uses in `POST /v1/notifications`.

```json
{ "preferences": [{ "category": "messages", "in_app": true, "push": false, "email": true }] }
```

`GET /v1/notification-preferences` returns the stored preferences. A category that the user never set is on.

## Push throttling

A member gets at most one alert for each channel in 10 seconds. A message that arrives inside this window sends a badge-only push:
it updates the badge on the app icon and shows no alert. The window is fixed.

The badge is the number of unread messages in channels that are not muted, plus the unread notifications, at most 999.

## What a push shows

The channel type sets the text of a message push with two settings:

- `push_content_mode`: `full` shows the sender and the text. `sender_only` shows the sender and "New message". `hidden` shows
  neither.
- `push_template`: the body, with the placeholders `{{sender}}`, `{{channel}}` and `{{text}}`.

A new channel type uses `full` and `{{sender}}: {{text}}`. A policy channel type uses `hidden` and `New message in {{channel}}`. The
sender always goes through the disclosure level of the recipient. See [disclosure levels](/guides/disclosure/).

The title is the channel name. The data of a push holds IDs only: `cid` and `message_id`, or `notification_id`.

## Push modes

The `push_mode` setting of the app chooses who sends the push. Change it on the app **Overview** page in **Settings**, or with
`PATCH /v1/apps/{app_id}/settings`.

| Mode       | Effect                                                                                                                                                 |
| ---------- | ------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `builtin`  | Parley sends the push through the providers of the app. This is the default.                                                                           |
| `delegate` | Parley sends a `notification.push_requested` event to your [webhooks](/guides/webhooks/) and [bridges](/guides/bridges/). Your backend sends the push. |
| `off`      | No push.                                                                                                                                               |

## Failures and retries

Parley writes one line in the delivery log for each device and attempt. A temporary failure, such as a 429 or a 5xx answer, is tried
again after 1 minute, 5 minutes, 30 minutes, 2 hours, 6 hours, 12 hours and 24 hours. A retry goes only to the devices that failed.

## Operator settings

Parley calls APNs and FCM through the outbound proxy in `HTTPS_PROXY` and trusts the extra certificates in `PARLEY_EXTRA_CA_FILE`.
Web Push calls go through the outbound guard, because a browser sets the endpoint. `PARLEY_APNS_URL`, `PARLEY_FCM_URL` and
`PARLEY_FCM_TOKEN_URL` replace the provider hosts, for example for a test service. See [configuration](/guides/configuration/).

## Problems

| Code                | Cause                                                                           |
| ------------------- | ------------------------------------------------------------------------------- |
| `validation_failed` | A field of a provider or a device breaks a rule. The detail names it.           |
| `conflict`          | The app already has a provider of this kind and name.                           |
| `not_found`         | The provider or the device does not exist, or the app has no Web Push provider. |
| `too_many_devices`  | The user has the most devices that the app limit `devices_per_user` allows.     |

See [problems](/reference/problems/).
