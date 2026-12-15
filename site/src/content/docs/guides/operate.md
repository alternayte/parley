---
title: Operate
description: Check, migrate, upgrade, back up, restore and scale a Parley instance.
---

The operator commands in this guide are server commands. They read the same `PARLEY_*` environment variables as a node.
Run them in a container or a pod that has the node environment. See [Configuration](/guides/configuration/) for the
variables and [CLI](/reference/cli/) for every command.

## Check an instance

`parley doctor` runs every check of the instance. It prints `pass` or `FAIL` for each check, with a reason for each
failure.

```sh
parley doctor
```

| Check                | What it tests                                                                                                    |
| -------------------- | ---------------------------------------------------------------------------------------------------------------- |
| `master_key`         | The master key loads from `PARLEY_MASTER_KEY` or `PARLEY_MASTER_KEY_FILE`.                                       |
| `database`           | The node connects to `PARLEY_DATABASE_URL`.                                                                      |
| `database_roles`     | The database roles are correct.                                                                                  |
| `row_level_security` | Every app table has forced row-level security.                                                                   |
| `migrations`         | The database has every migration of this version.                                                                |
| `queuebox_schema`    | QueueBox has migrated its `queuebox` schema.                                                                     |
| `event_tailer`       | The dispatcher is less than 60 seconds behind the newest event.                                                  |
| `dispatch_cursors`   | No dispatcher cursor is from the future.                                                                         |
| `smtp`               | The instance SMTP settings work.                                                                                 |
| `push_providers`     | The credentials of every push provider of every app work. APNs and FCM get a call that sends nothing to a phone. |
| `queuebox`           | QueueBox answers on `PARLEY_QUEUEBOX_URL`.                                                                       |
| `object_store`       | The node can write, read and delete an object in `PARLEY_STORAGE`.                                               |

Options:

- `--json` prints the result as JSON. The JSON also has the version, the edition, the number of applied migrations,
  the pending migrations, the QueueBox schema version and the dispatcher lag in seconds.
- `--check name,...` runs the report for the named checks only. For example, `parley doctor --check migrations`.

The command exits with code 0 when every reported check passes. It exits with code 1 when a check fails. It exits with
code 2 for an unknown check name.

An instance admin gets the same report over HTTP from `GET /v1/admin/status`. The `parley api` command calls it after
`parley login`:

```sh
parley api GET /v1/admin/status
```

### Probes

Each node serves two probes on its HTTP port. They need no authentication.

- `GET /healthz` answers `{"status":"ok"}` while the process runs. Use it as the liveness probe.
- `GET /readyz` checks the database, the migrations and the QueueBox tables. It answers 503 when a check fails or when
  the node stops. Use it as the readiness probe.

## Apply migrations

`parley migrate` applies the database migrations. It connects with the owner role from `PARLEY_OWNER_DATABASE_URL`.
The nodes connect with the app role, which cannot change the schema.

```sh
PARLEY_OWNER_DATABASE_URL=postgres://parley_owner:...@postgres/parley parley migrate
```

The command prints the number of migrations that it applied. Start QueueBox first: `parley migrate` fails until QueueBox
has migrated its own schema. Run `parley migrate` before you start the nodes. The `/readyz` probe fails until the
database has migrations.

## Upgrade

1. List the newer releases, their migrations and their breaking changes:

   ```sh
   parley upgrade check
   ```

   The command reads the release feed from GitHub. `--feed` or `PARLEY_RELEASE_FEED` sets another feed: a URL, a file
   path, or `-` for standard input. `--current` sets the version to upgrade from. `--json` prints JSON. When
   `PARLEY_DATABASE_URL` is set, the command also lists the migrations that the database lacks.

2. Read the breaking changes of each newer release.
3. Make a backup. See [Back up](#back-up).
4. Run `parley migrate` with the image of the next release.
5. Restart every node with the image of the next release.
6. Run `parley doctor`.

Upgrade one release at a time. A release adds new schema in its migrations. The release after it removes the old
schema. `parley upgrade check` names the next release in its output.

On Kubernetes, the `parley-migrate` job applies the migrations. Delete the job and apply it again with the new image.
The nodes wait in an init container until `parley doctor --check migrations` passes.

## Back up

`parley backup` writes the database, the object store and the key files into a new folder. It connects with
`PARLEY_ADMIN_DATABASE_URL`. This must be a database admin role, because only an admin reads the rows of every app. The
command needs `pg_dump` of the server's major version on `PATH`.

```sh
PARLEY_ADMIN_DATABASE_URL=postgres://postgres:...@postgres/parley parley backup --out /backups/2026-12-15
```

The folder holds:

- `database.dump`: a `pg_dump` of the database in custom format, from one snapshot.
- `objects/`: every object of the object store.
- `keys/`: the master key and the anchor key.
- `manifest.json`: the version, the row count and a content hash of each table, and a hash of each object and key file.

The key files open every data key in the dump. Keep `keys/` apart from the rest of the backup.

## Restore

`parley restore` loads a backup into an empty database and an empty object store. It needs `PARLEY_ADMIN_DATABASE_URL`
and `pg_restore` on `PATH`.

1. Create a new database.
2. Run `deploy/sql/roles.sql` on it as a database admin.
3. Set `PARLEY_MASTER_KEY_FILE` and `PARLEY_ANCHOR_KEY_FILE` to the paths where the nodes read the keys. The restore
   writes the key files of the backup there. If you set `PARLEY_MASTER_KEY` instead, it must equal `keys/master_key`.
4. Restore and compare:

   ```sh
   PARLEY_ADMIN_DATABASE_URL=postgres://postgres:...@postgres/parley parley restore --from /backups/2026-12-15 --verify
   ```

   `--verify` compares every table and object with the manifest. `--json` prints the result as JSON.

5. Start QueueBox.
6. Run `parley migrate`.
7. Start the nodes.

The restore refuses a database that already has Parley or QueueBox tables. It also resets the dispatcher cursors. Events
that the dispatcher had not passed when the backup was made lose their webhook, bridge and push deliveries. The command
prints how many.

### Dispatcher cursors

A node does not start when a dispatcher cursor is from the future. This happens after a restore by other means or after
a move to another PostgreSQL cluster. `parley doctor` then fails the `dispatch_cursors` check. Run:

```sh
PARLEY_OWNER_DATABASE_URL=postgres://parley_owner:...@postgres/parley parley dispatch reset
```

The command sets every dispatcher cursor to now. Clients with an older cursor get `resync_required`.

## Rotate the master key

The master key wraps one data key for each app. `parley secrets rotate-master` wraps every data key again under a new
master key.

1. Make a new key:

   ```sh
   parley secrets rotate-master --generate > /secrets/master_key.new
   ```

2. Run the rotation with the current key in `PARLEY_MASTER_KEY` or `PARLEY_MASTER_KEY_FILE`:

   ```sh
   parley secrets rotate-master --new-key-file /secrets/master_key.new
   ```

   `--new-key <base64>` gives the new key on the command line instead.

3. Set `PARLEY_MASTER_KEY` or `PARLEY_MASTER_KEY_FILE` to the new key on every node.
4. Restart every node.

A key is 32 random bytes in base64. A backup made before the rotation holds the old key in its `keys/` folder. Keep the
old key as long as you keep those backups.

## Move an app to another instance

`parley app export` writes one app into a new folder. `parley app import` loads it into another instance. Both
instances must run the same Parley version.

1. Make a key that seals the app's data key in the export:

   ```sh
   head -c 32 /dev/urandom | base64 > move.key
   ```

2. On the source instance, export the app by ID or by name:

   ```sh
   parley app export acme --out /exports/acme --with-keys --key-file move.key
   ```

3. Copy the folder and `move.key` to the target instance.
4. On the target instance, import the app:

   ```sh
   parley app import --from /exports/acme --key-file move.key
   ```

The export holds `app.json`, one file for each app table in `tables/`, the app's uploads and media in `objects/`,
`data_key.json` and `manifest.json`. It leaves out the realtime event log, presence, idempotency keys, the deliveries
log, export links, access tokens and dashboard roles. Clients resync on the new instance.

An export without `--with-keys` holds no data key. Its secrets and record content stay sealed, and `parley app import`
refuses it.

The import runs in one transaction. It refuses an app when the target instance already has the app, an app with the
same name, or the same API key. After the import it compares every table with the manifest and prints the result as
JSON.

## Run several nodes

Every node connects to the same PostgreSQL database, QueueBox and object store. Background jobs take a PostgreSQL
advisory lock, so one node runs each job at a time.

`PARLEY_ROLE` or `parley serve --role` sets what a node runs:

| Role     | What the node runs                                                                                          |
| -------- | ----------------------------------------------------------------------------------------------------------- |
| `all`    | Everything. This is the default.                                                                            |
| `api`    | The HTTP API, the WebSocket hub and presence. It does not run the dispatcher or the background jobs.        |
| `worker` | The HTTP API, the dispatcher, the background jobs and the ingest worker. It does not run the WebSocket hub. |

Every node serves the internal deliver endpoint on `PARLEY_INTERNAL_PORT` (default 8081). QueueBox calls it with
`PARLEY_DELIVER_TOKEN`. Do not publish this port outside the cluster.

Run at least one node with the role `all` or `worker`. Without one, no webhook, push or email leaves the instance, and
the `event_tailer` check fails when events wait. Send client WebSocket connections only to nodes with the role `all` or
`api`.

The dispatcher splits events into partitions. Worker nodes share the partitions. `PARLEY_DISPATCH_PARTITIONS` (default 8) sets the number at the first `parley migrate`. A later change has no effect.

## Dead deliveries

The commands in this section are remote commands. Run `parley login` first with an instance admin account.

Webhooks, push and email leave through the QueueBox outbox. QueueBox calls the deliver endpoint of a node. A row is dead
when QueueBox stops its retries.

1. Count the dead rows:

   ```sh
   parley deliveries list --dead
   ```

   This calls `GET /v1/admin/deliveries/dead`. Worker nodes also export the count as the `parley_dead_deliveries`
   metric. See [Observability](/guides/observability/).

2. Find the cause in the node logs of the deliver endpoint. A common cause is a wrong or missing
   `PARLEY_DELIVER_TOKEN`.
3. Fix the cause.
4. Ask QueueBox to deliver the rows again:

   ```sh
   parley api POST /v1/admin/deliveries/replay --data '{"created_after":"2026-12-15T00:00:00Z"}'
   ```

   The body selects rows by `created_after`, by `ids`, or by both. The answer gives the number of rows in `moved`. The
   route needs `PARLEY_QUEUEBOX_URL` and `PARLEY_QUEUEBOX_ADMIN_TOKEN` on the node. The audit log records each replay.

To deliver one webhook event again, see [Webhooks](/guides/webhooks/).
