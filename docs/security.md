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
| `job_runs` | The last run of each periodic job of the instance. |
| `consumer_checkpoints` | The dispatcher cursors of the instance. |
| `dispatch_config` | The dispatcher partition count of the instance. |
| `drel_migrations` | The migration history. |
| `dashboard_setup_tokens` | One-time links for the first instance admin. |
| `auth_*` | Dashboard accounts, sessions and second factors. |

A test fails when a table in schema `parley` has no forced policy and is not in this list.

## Secrets

App secrets and data keys are encrypted with AES-256-GCM. A master key wraps one data key for each app. API responses show only the last four characters of a secret. `parley secrets rotate-master` wraps all data keys again under a new master key.

## Dashboard sessions

Dashboard session cookies are `HttpOnly` and `SameSite=Lax`, and `Secure` when `PARLEY_PUBLIC_URL` uses HTTPS. The server refuses state-changing requests from other origins. Every account can turn on TOTP. Public sign-up is off: accounts come from `parley admin create-user`, an instance admin or the one-time setup link.

## Browser origins

Browser requests and WebSocket connections from another origin need that origin in the app setting `allowed_origins`. An empty list allows no browser origin. Server SDKs send no `Origin` header and are not affected.

## Client addresses

Parley limits requests without credentials by the client address. By default the client address is the address of the TCP peer, and Parley ignores `X-Forwarded-For`. Behind a load balancer or an ingress, set `PARLEY_TRUSTED_PROXIES` to the addresses or CIDR prefixes of the proxies, separated by commas. Parley then reads `X-Forwarded-For` from the right and uses the first address that is not a trusted proxy. A client cannot choose its address with this header, because Parley ignores the entries left of the last untrusted hop.
