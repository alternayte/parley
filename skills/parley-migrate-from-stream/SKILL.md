---
name: parley-migrate-from-stream
description: Move an app from Stream Chat to Parley - map concepts, tokens, users, channel types, channels, messages, webhooks and clients, and import the data so a rerun makes no copies. Use when the user asks to migrate, move or switch from Stream (GetStream) Chat to Parley.
---

# Migrate from Stream Chat

Most Stream Chat concepts have the same name in Parley. The full map of fields and calls:
https://parley-docs.pages.dev/guides/migrate-from-stream.md

| Stream Chat                            | Parley                                                                     |
| -------------------------------------- | -------------------------------------------------------------------------- |
| App, API key, API secret               | App, API key, app secret                                                   |
| Server-side token, user token          | Server token (`server: true`, `iat`), user token (`user_id`, `iat`, `exp`) |
| User role `user`, `moderator`, `admin` | The same roles                                                             |
| Channel `type:id`                      | Channel cid `type:id`                                                      |
| Channel type permissions               | `grants` in the channel type config                                        |
| Message `id`                           | `client_msg_id`; Parley sets its own `id`                                  |
| Custom fields                          | `custom` (at most 5 KB on a user)                                          |
| Webhook, before-message-send hook      | Webhook (up to 10 per app), before-send hook of a channel type             |

Differences to tell the user about:

- A user token needs `iat`, and by default `exp` with a lifetime of at most 30 days.
- Parley sets `created_at`. Keep the Stream time in `custom`.
- Parley has no pinned messages.
- A channel ID matches `^[a-zA-Z0-9_-]{1,64}$`. Give other Stream IDs a new ID and keep a map.

## Set the values

```sh title="Your values"
export PARLEY_URL=https://chat.example.com   # the Parley instance
export PARLEY_TOKEN=pk_...                    # an access token with the admin scope
```

Run the commands in the `deploy` folder of a Compose host, or replace `remote` with the `parley` binary after
`parley login`. The import needs `jq`, `curl` and `openssl`.

```sh
remote() { docker compose exec -T -e PARLEY_URL=http://localhost:8080 -e PARLEY_TOKEN="$PARLEY_TOKEN" parley parley "$@"; }
```

## Get the data out of Stream

Read the users, the channels with their members, and the messages of each channel with the Stream server SDK
(`queryUsers`, `queryChannels`, then `channel.query` page by page). Write them into one file in this shape:

```sh
cat > stream.json <<'EOF'
{
  "users": [
    {"id": "ana", "name": "Ana", "role": "admin", "plan": "pro"},
    {"id": "ben", "name": "Ben", "role": "user"}
  ],
  "channels": [
    {"type": "messaging", "id": "general", "name": "General", "members": ["ana", "ben"],
     "messages": [
       {"id": "msg-1", "user_id": "ana", "text": "Welcome!", "created_at": "2025-03-01T09:00:00Z"},
       {"id": "msg-2", "user_id": "ben", "text": "Thanks, glad to be here.", "created_at": "2025-03-01T09:02:00Z"}
     ]}
  ]
}
EOF
```

## Create the app

The secret is shown once. Store it in the backend's secret store.

```sh
app=$(remote apps create --data '{"name":"from-stream"}' --json)
PARLEY_API_KEY=$(printf '%s' "$app" | jq -r .app.api_key)
PARLEY_APP_SECRET=$(printf '%s' "$app" | jq -r .secret)
```

## Import

The import sends each record with an `Idempotency-Key`. If it stops, run it again within 24 hours: a repeat with the
same key and body gets the stored answer and makes no copy.

Make a server token. The backend does the same with `createServerToken` of `@parley/server`.

```sh
b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
head=$(printf '{"alg":"HS256","typ":"JWT"}' | b64url)
body=$(printf '{"server":true,"iat":%s}' "$(date +%s)" | b64url)
SERVER_TOKEN="$head.$body.$(printf '%s.%s' "$head" "$body" | openssl dgst -sha256 -hmac "$PARLEY_APP_SECRET" -binary | b64url)"
api() { # method path idempotency-key body
  curl -fsS -X "$1" "$PARLEY_URL$2" -H "Parley-Api-Key: $PARLEY_API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
    -H "Content-Type: application/json" -H "Idempotency-Key: $3" -d "$4"
}
```

Import in this order: users, channels, then the messages of each channel from oldest to newest.

```sh
import() {
  # Users, 100 in each call. Every field that Parley does not have goes into custom.
  jq -c '.users | range(0; length; 100) as $i | .[$i:$i + 100] | {users: map({id, name, role: (.role // "user"), custom: del(.id, .name, .role)})}' stream.json |
    while read -r batch; do
      api POST /v1/users "users-$(printf '%s' "$batch" | openssl dgst -sha256 | sed 's/.* //')" "$batch" >/dev/null
    done
  jq -c '.channels[]' stream.json | while read -r ch; do
    type=$(printf '%s' "$ch" | jq -r .type)
    id=$(printf '%s' "$ch" | jq -r .id)
    api POST /v1/channels "channel-$type-$id" "$(printf '%s' "$ch" | jq -c '{type, id, name, members: [.members[] | {user_id: .}]}')" >/dev/null
    printf '%s' "$ch" | jq -c '.messages | sort_by(.created_at)[]' | while read -r m; do
      api POST "/v1/channels/$type/$id/messages" "message-$(printf '%s' "$m" | jq -r .id)" \
        "$(printf '%s' "$m" | jq -c '{user_id, text, client_msg_id: .id, custom: {stream_created_at: .created_at}}')" >/dev/null
    done
  done
}
import
```

## Check the import

Compare the counts with the source. Run the import again: the counts stay the same.

```sh
count() { remote api GET "/v1/channels/messaging/general/messages?as_user=ana" --app from-stream | jq '[.items[] | select(.type == "message")] | length'; }
[ "$(count)" = "$(jq '.channels[0].messages | length' stream.json)" ]
import
[ "$(count)" = "$(jq '.channels[0].messages | length' stream.json)" ]
```

## Switch the clients and the backend

1. Create the other channel types, webhooks and push providers. Keep them in `parley.yaml` and apply it with
   `parley apply`.
2. Change the backend to sign Parley tokens: the skill `parley-integrate`.
3. Replace the Stream client with `@parley/client`, `@parley/react` or the widget.
4. For a live cut-over, import again at the switch: the keys skip what is already there.
