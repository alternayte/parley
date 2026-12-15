---
title: Configuration
description: Set the environment variables of a Parley node and keep the configuration of an app in a parley.yaml file.
---

Parley has two kinds of configuration:

- Environment variables configure a node: its database, its keys, its ports and its role.
- A `parley.yaml` file configures one app: its settings, policy templates, blocklists, channel types, webhooks, hooks,
  push providers and email.

## Environment variables of the server

`parley serve` and the server commands read these variables. An empty variable counts as unset. A node does not start
when a value has the wrong form, for example a port that is not a number.

| Name                            | Default                               | Meaning                                                                                                                                                                                                                                                                                                                                                                                     |
| ------------------------------- | ------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `PARLEY_DATABASE_URL`           | none, required                        | The PostgreSQL connection URL of the `parley_app` role. The server uses it for all app data. Each node opens at most 8 connections per CPU for requests (at least 16 and at most 64), and 4 per CPU plus 2 for event delivery. Add `pool_max_conns=N` to the URL to set another number for requests. Set `max_connections` of PostgreSQL above the sum for all nodes, plus 40 for QueueBox. |
| `PARLEY_OWNER_DATABASE_URL`     | none                                  | The connection URL of the `parley_owner` role. `parley migrate`, `parley dispatch reset` and `parley audit purge` need it.                                                                                                                                                                                                                                                                  |
| `PARLEY_MASTER_KEY`             | none                                  | The master key: 32 random bytes in base64. It wraps the data key of each app. Set this variable or `PARLEY_MASTER_KEY_FILE`.                                                                                                                                                                                                                                                                |
| `PARLEY_MASTER_KEY_FILE`        | none                                  | A file that holds the master key. Parley reads it when `PARLEY_MASTER_KEY` is not set.                                                                                                                                                                                                                                                                                                      |
| `PARLEY_PUBLIC_URL`             | `http://localhost:8080`               | The base URL where people reach the instance. Setup links, password reset links, device login links, export downloads and email links use it. The dashboard accepts only this origin.                                                                                                                                                                                                       |
| `PARLEY_ROLE`                   | `all`                                 | `all`, `api` or `worker`. An `api` node serves HTTP and WebSocket clients. A `worker` node runs the dispatcher, the jobs and ingest. `parley serve --role` overrides it.                                                                                                                                                                                                                    |
| `PARLEY_HTTP_PORT`              | `8080`                                | The port of the API, the WebSocket endpoint and the dashboard.                                                                                                                                                                                                                                                                                                                              |
| `PARLEY_INTERNAL_PORT`          | `8081`                                | The port of the deliver endpoint. QueueBox calls it to send webhooks, push and email. Do not publish this port.                                                                                                                                                                                                                                                                             |
| `PARLEY_DELIVER_TOKEN`          | none                                  | The token that QueueBox sends to the deliver endpoint. Without it, the endpoint refuses every call, and no webhook, push or email leaves.                                                                                                                                                                                                                                                   |
| `PARLEY_QUEUEBOX_URL`           | none                                  | The HTTP address of QueueBox.                                                                                                                                                                                                                                                                                                                                                               |
| `PARLEY_QUEUEBOX_ADMIN_TOKEN`   | none                                  | The admin token of QueueBox. The webhook delivery routes need it and `PARLEY_QUEUEBOX_URL`.                                                                                                                                                                                                                                                                                                 |
| `PARLEY_STORAGE`                | `disk:/data`                          | The object store for uploads and exports: `disk:/path` or `s3://bucket/prefix`. S3 credentials and the region come from the standard AWS variables. The region is `us-east-1` when it is unset.                                                                                                                                                                                             |
| `PARLEY_S3_ENDPOINT`            | none                                  | The endpoint of an S3-compatible store, for example MinIO.                                                                                                                                                                                                                                                                                                                                  |
| `PARLEY_ALLOW_PRIVATE_NETWORKS` | `false`                               | `true` lets outbound calls (webhooks, hooks, push, SMTP) go to private and loopback addresses.                                                                                                                                                                                                                                                                                              |
| `PARLEY_TRUSTED_PROXIES`        | none                                  | A comma-separated list of addresses or prefixes, for example `10.0.0.0/8`. Parley reads the client address from `X-Forwarded-For` only when the peer is in this list.                                                                                                                                                                                                                       |
| `PARLEY_BOOTSTRAP_ADMIN_EMAIL`  | none                                  | When no instance admin exists, `parley serve` prints a one-time setup link for this email to standard error.                                                                                                                                                                                                                                                                                |
| `PARLEY_OTLP_ENDPOINT`          | none                                  | The base URL of an OTLP/HTTP collector. It turns on trace and metrics export. See [Observability](/guides/observability/).                                                                                                                                                                                                                                                                  |
| `PARLEY_TELEMETRY`              | `off`                                 | `off`, or the `http` or `https` URL of a telemetry collector. With a URL, the instance sends one report each day.                                                                                                                                                                                                                                                                           |
| `PARLEY_DISPATCH_PARTITIONS`    | `8`                                   | The number of dispatcher partitions. Only the first `parley migrate` uses it.                                                                                                                                                                                                                                                                                                               |
| `PARLEY_ANCHOR_KEY`             | none                                  | The anchor key of record channels: an Ed25519 seed of 32 bytes in base64.                                                                                                                                                                                                                                                                                                                   |
| `PARLEY_ANCHOR_KEY_FILE`        | none                                  | A file that holds the anchor key. Parley reads it when `PARLEY_ANCHOR_KEY` is not set.                                                                                                                                                                                                                                                                                                      |
| `PARLEY_DASHBOARD_DIR`          | none                                  | A folder from which the node serves the dashboard instead of the built-in copy. Use it for dashboard development.                                                                                                                                                                                                                                                                           |
| `PARLEY_EXTRA_CA_FILE`          | none                                  | A PEM file of certificates that outbound TLS trusts in addition to the system roots.                                                                                                                                                                                                                                                                                                        |
| `HTTP_PROXY`, `http_proxy`      | none                                  | The proxy for outbound `http` URLs.                                                                                                                                                                                                                                                                                                                                                         |
| `HTTPS_PROXY`, `https_proxy`    | none                                  | The proxy for outbound `https` URLs.                                                                                                                                                                                                                                                                                                                                                        |
| `NO_PROXY`, `no_proxy`          | none                                  | The hosts that do not use the proxy.                                                                                                                                                                                                                                                                                                                                                        |
| `PARLEY_APNS_URL`               | Apple's hosts                         | Replaces the APNs hosts. Use it only with a test APNs server.                                                                                                                                                                                                                                                                                                                               |
| `PARLEY_FCM_URL`                | `https://fcm.googleapis.com`          | Replaces the FCM host. Use it only with a test FCM server.                                                                                                                                                                                                                                                                                                                                  |
| `PARLEY_FCM_TOKEN_URL`          | `https://oauth2.googleapis.com/token` | Replaces the Google token URL for FCM. Use it only with a test server.                                                                                                                                                                                                                                                                                                                      |
| `PARLEY_LOG_LEVEL`              | info                                  | `debug` adds one log line for each request and each delivery. Any other value keeps the info level.                                                                                                                                                                                                                                                                                         |
| `PARLEY_LICENSE_KEY`            | none                                  | The Enterprise licence key. Only the Enterprise build reads it. At start, the node stores the key when it differs from the stored key.                                                                                                                                                                                                                                                      |
| `OTEL_EXPORTER_OTLP_HEADERS`    | none                                  | The standard OpenTelemetry variable for headers on OTLP requests, for example a collector token.                                                                                                                                                                                                                                                                                            |

Make a master key with the `parley` binary:

```sh
parley secrets rotate-master --generate
```

The command prints a new random key and changes nothing.

## Environment variables of the commands

Some commands read more variables. The server does not read them.

| Name                         | Default                                            | Meaning                                                                                                                              |
| ---------------------------- | -------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| `PARLEY_ADMIN_DATABASE_URL`  | none                                               | A database admin connection URL that can read every row. `parley backup` and `parley restore` need it.                               |
| `PARLEY_ADMIN_PASSWORD`      | none                                               | The password for `parley admin create-user`. Without it, the command reads the password from standard input.                         |
| `PARLEY_RELEASE_FEED`        | the GitHub release feed                            | The release feed of `parley upgrade check`: a URL or a path.                                                                         |
| `PARLEY_CLI_CONFIG`          | `parley/cli.json` in the user configuration folder | The file where `parley login` keeps its contexts.                                                                                    |
| `PARLEY_URL`, `PARLEY_TOKEN` | none                                               | The instance URL and the access token for the remote commands. They apply when both are set and the command has no `--context` flag. |

## Configuration as code

A `parley.yaml` file declares the configuration of one app. Keep it in your repository. The remote commands send it to
the instance:

- `parley plan` lists what `parley apply` would change. It changes nothing.
- `parley apply` makes the changes in one transaction. If one change fails, nothing changes.
- `parley export` writes the current configuration of the app as a `parley.yaml` file.

The commands use the login of `parley login`. See [CLI](/reference/cli/).

### The routes

The commands call these routes. The caller must be a server token, a dashboard app admin, or an access token with an app and the scope that the route needs.

| Route                   | What it does                                                                          |
| ----------------------- | ------------------------------------------------------------------------------------- |
| `POST /v1/config/plan`  | Runs every check of apply and returns the changes. Nothing changes.                   |
| `POST /v1/config/apply` | Applies the file in one transaction. A second apply of the same file changes nothing. |
| `GET /v1/config/export` | Returns the configuration of the app. Values at their defaults are left out.          |

The body of plan and apply is `{"config": <file>}`, where `<file>` is the YAML file as JSON.

### The file

Each top-level key is optional. Apply manages only what the file names. Apply deletes nothing.

```yaml
settings:
  allowed_origins: [https://app.acme.test]
  client_channel_creation: contacts

policy_templates:
  - name: blind
    preset: peer_review_double_blind

blocklists:
  - name: profanity
    words: [darn, heck]

channel_types:
  - name: support
    config:
      max_members: 50
      blocklists: [{ name: profanity, action: mask }]
  - name: papers
    policy_template: blind

webhooks:
  - url: https://hooks.acme.test/parley
    events: [message.new]

hooks:
  - channel_type: support
    url: https://hooks.acme.test/before-send

push_providers:
  - kind: apns
    key_p8: ${file:keys/AuthKey.p8}
    key_id: ${APNS_KEY_ID}
    team_id: ${APNS_TEAM_ID}
    bundle_id: test.acme.chat

email:
  host: smtp.acme.test
  username: parley
  password: ${SMTP_PASSWORD}
  from: chat@acme.test
```

| Key                | What it declares                                                                                                                                                                                           |
| ------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `settings`         | App settings by key, for example `allowed_origins`, `client_channel_creation`, `push_mode`, `email_mode`, `jwks` and `limits`. Keys that the file leaves out keep their value. An unknown key is an error. |
| `policy_templates` | A disclosure policy template by `name`, with a `preset` or a `definition`. Give one of the two. See [Disclosure](/guides/disclosure/).                                                                     |
| `blocklists`       | A list of `words` by `name`. `mode` is `word` (default) or `regex`. A channel type assigns a blocklist in `config.blocklists`.                                                                             |
| `channel_types`    | A channel type by `name`. `config` holds only the keys that differ from the defaults. `policy_template` and `record` cannot change after the type exists.                                                  |
| `webhooks`         | A webhook by `url`. `events` is empty for every event. `disclosure` is `full` (default) or `handles`. `status` is `active` (default), `paused` or `disabled`.                                              |
| `hooks`            | The before-send hook of a `channel_type`, with `url`. `timeout_ms` defaults to 1500. `failure_mode` is `allow` or `reject`. `enabled` defaults to `true`.                                                  |
| `push_providers`   | A push provider by `kind` (`apns`, `fcm` or `webpush`) and `name` (default `default`). See [Push notifications](/guides/push/).                                                                            |
| `email`            | The SMTP settings of the app: `host`, `port`, `username`, `password`, `tls` (`starttls`, `tls` or `none`), `from` and `digest_delay_min` (default 30). See [Email](/guides/email/).                        |

The default of `failure_mode` is `reject` for a record channel type and a channel type with a policy template. For
other channel types it is `allow`. The default of `port` follows `tls`: 587 for `starttls`, 465 for `tls` and 25 for
`none`.

### Secrets in the file

Do not write credentials into the file. The CLI replaces two kinds of string values before it sends the file:

- `${NAME}` becomes the value of the environment variable `NAME`. The command stops when the variable is not set.
- `${file:PATH}` becomes the content of the file at `PATH`. A relative path starts at the folder of the YAML file.

The value must be the whole string. Text around the reference stays as it is.

Push credentials and the SMTP password are write only. An export leaves them out. An apply without them keeps the stored
values.

Parley makes the signing secret of each new webhook and hook. Apply shows each new secret once:

```text
secret of https://hooks.acme.test/parley (shown once): whsec_...
```

### Apply a file

1. Log in to the instance:

   ```sh
   parley login https://chat.acme.test --context acme
   ```

2. Check what changes:

   ```sh
   parley plan -f parley.yaml --app acme
   ```

3. Apply the file:

   ```sh
   parley apply -f parley.yaml --app acme
   ```

4. Copy the webhook and hook secrets from the output. Parley does not show them again.

`parley apply --dry-run` is the same as `parley plan`. Use `-f -` to read the file from standard input. Add `--json` to
get the result as JSON.

When a change fails, the command prints the problem and changes nothing. For example, a policy template change that
lowers what a member of a live channel can see fails with `disclosure_would_decrease`. See
[Problems](/reference/problems/).

### Export a file

```sh
parley export --app acme -o parley.yaml
```

Without `-o`, the command prints the file. `--json` writes JSON instead of YAML. An apply of an exported file changes
nothing.
