# Parley

Parley is an in-app messaging server that you host yourself. It gives your app 1:1 and group chat, history, unread counts and realtime delivery over WebSocket.

Status: early development (`v0.0.x`). The API can change.

## Documentation

The docs site is in `site/` (Starlight). Run `bun run --cwd site dev` to read it locally. It has the quickstarts for
Docker Compose and Kubernetes, the guides, the examples and the API reference.

Every docs page is also served as Markdown, with `llms.txt` and `llms-full.txt`. The folder `skills/` holds Agent
Skills for coding agents: install, integrate, policies, migrate from Stream Chat, and operate. `just docs` runs the
commands of each skill on a fresh Compose stack.

## Quickstart

You need Docker with Compose.

1. Start the stack:

   ```sh
   cd deploy
   docker compose up -d --build
   ```

   The first start makes random passwords and keys in a Docker volume. Node 1 serves the dashboard and the API on <http://localhost:8080>. Node 2 serves the API on <http://localhost:8090>.

   To check the stack, run `sh quickstart.sh`. It makes an app named `quickstart`, sends a message as one user and reads it as another user.

2. Get the one-time setup link:

   ```sh
   docker compose logs parley | grep setup
   ```

3. Open the link. Set a password for `admin@example.com`. Sign in.
4. Create an app. Copy the API key and the app secret. The dashboard shows the secret only once.
5. On the app page, add `http://localhost:5173` to the allowed browser origins. Save.
6. Start the plain HTML example. It needs [Bun](https://bun.sh):

   ```sh
   bun install
   cd examples/plain-html
   PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> bun run start
   ```

7. Open <http://localhost:5173> in two browsers. Sign in as two users, one on node 1 and one on node 2. Open a 1:1 or create a group, then send messages.

## Parts

| Path | What it is | Licence |
|---|---|---|
| `cmd/parley`, `internal/` | The server: API, WebSocket, dashboard, worker and operator commands | AGPL-3.0 |
| `web/dashboard` | The dashboard (React) | AGPL-3.0 |
| `sdk/client` | `@parley/client` for browsers, Node 22 or later, and React Native | Apache-2.0 |
| `examples/` | Example apps | Apache-2.0 |
| `skills/` | Agent Skills for coding agents | Apache-2.0 |
| `deploy/` | Compose file, QueueBox configuration and database roles | AGPL-3.0 |
| `api/` | The generated OpenAPI document and JSON Schemas | AGPL-3.0 |

## Operator commands

Run `parley help` for the full list. The main commands:

- `parley serve [--role api|worker|all]` runs a node.
- `parley migrate` applies the database migrations with the owner role.
- `parley doctor` runs the readiness checks.
- `parley admin create-user <email>` makes a dashboard account. It reads the password from standard input.
- `parley admin reset-password <email>` prints a password reset link.
- `parley token user <app_id> <user_id>` prints a user token for tests.
- `parley secrets rotate-master --new-key-file <path>` wraps all data keys under a new master key.
- `parley record verify <cid> --app <id>` checks the hash chain and the anchors of a record channel.
- `parley record verify --export <dir> --public-key <key>` checks an unpacked full export offline.
- `parley record public-key` prints the public anchor key. Give it to auditors who check exports.

## Logs and tracing

- Each node writes JSON log lines to standard error. Set `PARLEY_LOG_LEVEL=debug` to get one line for each request and each delivery.
- A log line in a request has `request_id`. Each answer has the same ID in the `X-Request-Id` header. A caller can send its own `X-Request-Id`.
- Tracing and metrics export are off by default. Set `PARLEY_OTLP_ENDPOINT` to the base URL of an OTLP/HTTP collector, for example `http://collector:4318`, to turn them on. The node then sends traces to `/v1/traces` and the `/metrics` values to `/v1/metrics`. The standard `OTEL_EXPORTER_OTLP_HEADERS` variable sets headers, for example a collector token.
- With tracing on, a log line also has `trace_id` and `span_id`. A send has one trace: the API request, its database queries, the dispatcher and the delivery from the QueueBox outbox. Webhook calls to customers do not carry the trace ID.

## Development

You need Go 1.26, Bun, Docker and [just](https://github.com/casey/just).

- `just ci` runs code generation checks, formatting, lint, type checks, the tests, the quickstart check and the end-to-end specs, and the bundle sizes. The tests start PostgreSQL and QueueBox in containers.
- `just release-check` runs `just ci`, the Kubernetes check on a kind cluster, and a release dry run (`scripts/release.sh`). Run it before a release tag. A pushed tag `vX.Y.Z` starts the release workflow, which pushes the signed images and the packages.
- `just e2e` builds the image, starts a fresh Compose stack on ports 18080 and 18090, runs the quickstart check on it, then the Playwright specs in `tests/e2e`.
- `just smoke` runs the quickstart check alone, on a fresh stack on port 28080.
- `just build` builds the dashboard and the server binary.
- `just up` builds the image and starts the Compose stack.

See `docs/security.md` for the security model and `docs/problems.md` for the API error types.

## Licence and contributions

- The server, the dashboard, the deploy files and the tests use the GNU Affero General Public License 3.0 (`LICENSE`).
- `sdk/`, `examples/` and `skills/` use the Apache License 2.0, so apps that embed the client and agents that load the
  skills carry no copyleft.
- Contributions need the Contributor License Agreement in `CLA.md`.
- `TRADEMARKS.md` says how you can use the name "Parley". A fork must use another name and logo.
