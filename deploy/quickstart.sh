#!/bin/sh
# Checks a running Compose stack from this folder. It makes an app, two users and a channel,
# sends a message as one user, and reads it as the other user. It needs only Docker and curl.
#
#   sh quickstart.sh            (node 1 on http://localhost:8080)
#   PARLEY_URL=http://localhost:18080 COMPOSE_PROJECT_NAME=other sh quickstart.sh
#   PARLEY_URL=http://localhost:8080 PARLEY_CLI="kubectl exec -i deploy/parley -c parley -- parley" sh quickstart.sh
set -eu
cd "$(dirname "$0")"
base="${PARLEY_URL:-http://localhost:8080}"

# PARLEY_CLI runs the parley command next to a node. The default is the node of this Compose stack.
parley() { ${PARLEY_CLI:-docker compose exec -T parley sh /etc/parley/env.sh} "$@"; }
field() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }
call() { # method path token [body]
  curl -fsS -X "$1" "$base$2" -H "Parley-Api-Key: $key" -H "Authorization: Bearer $3" -H "Content-Type: application/json" ${4:+-d "$4"}
}

created=$(parley app create quickstart)
app=$(printf '%s' "$created" | field id)
key=$(printf '%s' "$created" | field api_key)
server=$(parley token server "$app")
call POST /v1/users "$server" '{"users":[{"id":"ana","name":"Ana"},{"id":"ben","name":"Ben"}]}' >/dev/null
call POST /v1/channels "$server" '{"type":"messaging","id":"quickstart","members":[{"user_id":"ana"},{"user_id":"ben"}]}' >/dev/null

text="hello from the quickstart $(date +%s)"
call POST /v1/channels/messaging/quickstart/messages "$(parley token user "$app" ana)" "{\"text\":\"$text\"}" >/dev/null
ben=$(parley token user "$app" ben)
if ! call GET /v1/channels/messaging/quickstart/messages "$ben" | grep -q "\"text\":\"$text\""; then
  echo "quickstart: ben did not receive the message" >&2
  exit 1
fi
i=0
until call GET /v1/me "$ben" | grep -q '"total_unread_count":1'; do
  i=$((i + 1))
  if [ "$i" -gt 50 ]; then
    echo "quickstart: ben's unread count did not become 1" >&2
    exit 1
  fi
  sleep 0.1
done
echo "quickstart: ana sent a message and ben received it (app $app)"
