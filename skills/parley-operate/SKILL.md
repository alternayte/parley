---
name: parley-operate
description: Operate a self-hosted Parley instance - check its health, plan an upgrade, back up, test a restore, rotate the master key, replay dead deliveries and scale the nodes. Use when the user asks to check, upgrade, back up, restore, rotate keys of, troubleshoot or scale a Parley instance.
---

# Operate a Parley instance

Two kinds of command:

- Server commands (`doctor`, `migrate`, `backup`, `restore`, `secrets`, `upgrade check`) run with the node
  environment: in a node container or pod.
- Remote commands (`api`, `deliveries`, `usage`, `audit`) run anywhere with an access token.

Full guide: https://parley-docs.pages.dev/guides/operate.md

## Set the values

```sh title="Your values"
export PARLEY_TOKEN=pk_...    # an access token with the admin scope (for the remote commands)
```

The commands below are for a Compose host, in the `deploy` folder. On Kubernetes use
`kubectl exec -i deploy/parley -c parley -- parley` for the server commands.

```sh
parley() { docker compose exec -T parley sh /etc/parley/env.sh "$@"; }
remote() { docker compose exec -T -e PARLEY_URL=http://localhost:8080 -e PARLEY_TOKEN="$PARLEY_TOKEN" parley parley "$@"; }
```

## Check the health

`parley doctor` exits with 0 when every check passes. Each failed check gives its reason. The JSON also has the
version, the pending migrations and the dispatcher lag.

```sh
parley doctor
parley doctor --json | jq -e '.pass and (.migrations_pending | length) == 0'
remote api GET /v1/admin/status | jq -e '.version'
```

When a check fails, fix the cause that it names before you do anything else. Do not restart nodes to hide a failure.

## Plan an upgrade

`parley upgrade check` lists the newer releases, their migrations and their breaking changes. Read every breaking
change to the user before the upgrade.

```sh
parley upgrade check
```

Then, one release at a time:

1. Make a backup (next section).
2. Set `PARLEY_IMAGE` to the image of the next release, for example `ghcr.io/alternayte/parley:1.0.0`.
3. Run `docker compose up -d --wait`: the `migrate` service applies the migrations before the nodes start.
4. Run `parley doctor`.

## Back up

The backup holds the database dump, the uploads and the key files. Keep the `keys` folder apart from the rest:
together they open every message.

```sh
backup="/data/backups/$(date -u +%Y%m%dT%H%M%SZ)"
parley backup --out "$backup"
docker compose cp "parley:$backup" ./backup
```

## Test the restore

A backup counts only after a restore of it works. Restore it into a new database of the same server, with the keys
and the uploads in a scratch folder. `--verify` compares every table and object with the backup.

```sh
docker compose exec -T postgres psql -U postgres -q -c 'CREATE DATABASE parley_restore_check'
docker compose exec -T -e PARLEY_DB_NAME=parley_restore_check -e PARLEY_MASTER_KEY_FILE=/tmp/restore/master_key \
  -e PARLEY_ANCHOR_KEY_FILE=/tmp/restore/anchor_key -e PARLEY_STORAGE=disk:/tmp/restore/objects \
  parley sh /etc/parley/env.sh restore --from "$backup" --verify
docker compose exec -T postgres psql -U postgres -q -c 'DROP DATABASE parley_restore_check'
docker compose exec -T parley rm -rf /tmp/restore
```

To restore after a loss, follow the restore steps of the guide: an empty database, the roles, the keys of the backup,
then QueueBox, `parley migrate` and the nodes.

## Rotate the master key

The master key wraps the data key of each app. On Compose it is the file `master_key` in the `secrets` volume. Make a
new key, wrap every data key again, then put the new key in place and restart the nodes.

```sh
app=$(parley app list | head -1 | cut -d' ' -f1)
docker compose run --rm --no-deps -T --entrypoint sh secrets -c \
  'head -c 32 /dev/urandom | base64 > /secrets/master_key.new && chmod 0444 /secrets/master_key.new'
parley secrets rotate-master --new-key-file /secrets/master_key.new
docker compose run --rm --no-deps -T --entrypoint sh secrets -c 'mv /secrets/master_key.new /secrets/master_key'
docker compose restart parley parley-2
docker compose up -d --wait
parley doctor --check master_key
parley token server "$app" >/dev/null
```

The last command opens an existing app with the new key. A backup made before the rotation holds the old key: keep
the old key as long as you keep those backups.

## Dead deliveries

A delivery is dead when QueueBox stops its retries. Count them, find the cause in the node logs, fix it, then replay.

```sh
remote deliveries list --dead --json | jq '.'
```

To replay the rows after the fix:
`remote api POST /v1/admin/deliveries/replay --data '{"created_after":"<RFC 3339 time>"}'`. The answer gives the
number of rows in `moved`.

## Scale

Every node connects to the same database, QueueBox and object store. `PARLEY_ROLE` sets what a node runs: `all`
(default), `api` (HTTP and WebSocket) or `worker` (dispatcher and jobs). Keep at least one `all` or `worker` node.
On Kubernetes, scale with `kubectl scale deploy/parley --replicas=<n>`; the disruption budget keeps one pod up.

## Rules

- Ask the user before a restore, a key rotation or a replay. Tell them what changes.
- Never print the master key, a database password or an access token into a log, a ticket or a chat.
- Never delete the `secrets` volume (`docker compose down -v`) of an instance in use.
