# Security model

## App isolation

Parley keeps the data of each app apart with PostgreSQL row-level security.

- The server connects as the role `parley_app`. This role has no `BYPASSRLS` and cannot change the schema.
- Each transaction sets `parley.app_id`. Every app table has a forced policy that shows only the rows of that app.
- A transaction without `parley.app_id` sees only instance rows. It gets no error.
- The dispatcher and the event tailer read `event_log` across apps with `parley.instance_reader` on. No other table has this policy.

These tables in schema `parley` have no row-level security, because they belong to the instance:

| Table | Reason |
|---|---|
| `apps` | The app registry. The API key lookup runs before an app is known. |
| `presence` | The presence cache of the instance, keyed by app. |
| `nodes` | The live nodes of the instance and their heartbeats. |
| `url_previews` | Instance-wide cache of fetched public URL previews, keyed by URL hash. |
| `instance_settings` | The one row of instance settings: bridges, ingest and delivery limits. |
| `access_tokens` | Management API tokens. The lookup by hash runs before the app is known. Only hashes are stored. |
| `device_codes` | Pending `parley login` requests (device authorization). They hold no secret: the token is made when the CLI polls after approval. |
| `ingest_inbox` | Processed ingest command IDs. Each ID starts with its app ID, which the ingest worker checks. |
| `job_runs` | The last run of each periodic job of the instance. |
| `consumer_checkpoints` | The dispatcher cursors of the instance. |
| `dispatch_config` | The dispatcher partition count of the instance. |
| `drel_migrations` | The migration history. |
| `dashboard_setup_tokens` | One-time links for the first instance admin. |
| `auth_*` | Dashboard accounts, sessions and second factors. |

A test fails when a table in schema `parley` has no forced policy and is not in this list.

## Secrets

App secrets and data keys are encrypted with AES-256-GCM. A master key wraps one data key for each app. Webhook and hook secrets, push provider credentials, VAPID private keys, device tokens and SMTP settings are encrypted with the data key of their app. API responses show only the last four characters of a secret, and never show push credentials. `parley secrets rotate-master` wraps all data keys again under a new master key.

## Backups

`parley backup` and `parley restore` connect as the database admin with `PARLEY_ADMIN_DATABASE_URL`. Every app table has forced row-level security, and no Parley role bypasses it, so only the database admin reads every row. In Compose, `deploy/parley-env.sh` sets this URL only for these two commands.

A backup folder holds `keys/` with the master key and the anchor key. The key files open every data key in the dump. Keep `keys/` apart from the rest of the backup.

Restore loads into an empty database after `deploy/sql/roles.sql`, before QueueBox and `parley migrate`. Put the key files of the backup in place first. `parley restore --verify` compares the row count and a content hash of every table, and the SHA-256 of every object, with the manifest of the backup. Restore resets the dispatcher cursors: events that were not dispatched when the backup was made get no deliveries.

## Record channels

A record channel keeps every event in `record_log`, an append-only hash chain. The server role can only read and insert rows in `record_log`. Rows name people by random subject IDs. Message content is encrypted with a content key for each subject. An instance Ed25519 key (`PARLEY_ANCHOR_KEY` or `PARLEY_ANCHOR_KEY_FILE`, the base64 of a 32-byte seed) signs the chain head every day, at each legal hold change and for each full export with the record log. Without the key the node signs nothing, and `verify` reports zero anchors.

## Erasure and retention

`DELETE /v1/users/{id}` deletes or anonymizes a user. In record channels it destroys the user's content keys and subject rows. Nothing that stays in `record_log`, `event_log` or `audit_log` for a record channel links to the user. These keep a user ID after an erasure:

- `event_log` rows of standard channels and user events, until their daily partition is dropped after 30 days.
- `audit_log` rows about standard channels and dashboard actions. The server role cannot delete audit rows.
- QueueBox outbox and inbox rows, until QueueBox retention deletes them after 7 days.
- `idempotency_keys` responses, for 24 hours.
- Backups, until they expire. Keep backup retention at 35 days or less.

A legal hold on a channel or a user makes the erasure of that content wait until the release. `erasure_requests` names the user only by a keyed hash.

A deleted app keeps its data for 30 days. Then a job deletes its rows, upload objects, content keys and data key. `audit_log` and `record_log` rows stay and are unreadable without the keys.

## Dashboard sessions

Dashboard session cookies are `HttpOnly` and `SameSite=Lax`, and `Secure` when `PARLEY_PUBLIC_URL` uses HTTPS. The server refuses state-changing requests from other origins. Every account can turn on TOTP. Public sign-up is off: accounts come from `parley admin create-user`, an instance admin or the one-time setup link.

## Browser origins

Browser requests and WebSocket connections from another origin need that origin in the app setting `allowed_origins`. An empty list allows no browser origin. Server SDKs send no `Origin` header and are not affected.

## Client addresses

Parley limits requests without credentials by the client address. By default the client address is the address of the TCP peer, and Parley ignores `X-Forwarded-For`. Behind a load balancer or an ingress, set `PARLEY_TRUSTED_PROXIES` to the addresses or CIDR prefixes of the proxies, separated by commas. Parley then reads `X-Forwarded-For` from the right and uses the first address that is not a trusted proxy. A client cannot choose its address with this header, because Parley ignores the entries left of the last untrusted hop.

## Outbound connections

Webhooks, the before-send hook, URL previews, JWKS fetches, Web Push and the SMTP override of an app go through the outbound guard. A browser names the Web Push endpoint and an app admin names its SMTP host, so the guard checks them like a webhook URL. The instance SMTP settings use the extra CA without the address check. The guard refuses cloud metadata addresses always, and loopback, private, link-local and CGNAT addresses unless `PARLEY_ALLOW_PRIVATE_NETWORKS` is `true`. It resolves a host name once and connects to the checked address, so a second DNS answer cannot change the target.

`HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` send these calls through a proxy. The guard then resolves and checks the target host before each request, redirects included, and connects to the proxy without a check. The proxy resolves the host name again. Configure the proxy to refuse private and metadata addresses as well.

`PARLEY_EXTRA_CA_FILE` names a PEM file of CA certificates. Outbound TLS trusts them together with the system roots. A bad file stops the node at start.

APNs and FCM calls go to fixed hosts: Apple's APNs hosts, `https://fcm.googleapis.com` and `https://oauth2.googleapis.com/token`. They use the proxy and the extra CA, but not the address check. Parley ignores the `token_uri` in a service account file. `PARLEY_APNS_URL`, `PARLEY_FCM_URL` and `PARLEY_FCM_TOKEN_URL` replace these hosts for a test service; only the operator sets them.
