# Parley

## What this is

Parley is a self-hosted in-app messaging server: one Go binary (`cmd/parley`) is the API, the WebSocket hub, the dashboard host and the operator CLI. It runs with PostgreSQL and the QueueBox companion, and ships a TypeScript client (`sdk/client`) and a React dashboard (`web/dashboard`).

## Run

- `just up` builds the image and starts the Compose stack in `deploy/`: node 1 on port 8080 with the dashboard, node 2 on port 8090.
- `docker compose logs parley | grep setup` in `deploy/` prints the one-time link for the first dashboard admin.
- `sh deploy/quickstart.sh` checks a running stack: it sends a message as one user and reads it as another.
- `just build` builds the dashboard and the server binary into `bin/parley`.

## Test

- The gate is `just ci`; this repo has no check recipe. It runs `just gen-check`, `just fmt-check`, `just lint`, `just test`, `just e2e`, `just bundle-size` and `just docs` (the docs site, the examples, the Compose quickstart page and the skills in `skills/`).
- `just release-check` runs `just ci`, `just release-smoke` (the kustomize base on kind) and `just release-dry-run` (`scripts/release.sh`: images, signatures, packages and sizes, in a local registry). Run it before a tag and after a change to `deploy/k8s`.
- Pushing a tag `vX.Y.Z` runs `.github/workflows/release.yml`, which runs `scripts/release.sh --push`.
- `just test` runs the Go tests with `-race`. Integration tests start PostgreSQL and QueueBox through testcontainers.
- `just e2e` builds the image, starts a fresh stack on ports 18080 and 18090, runs `deploy/quickstart.sh` on it, then the Playwright specs in `tests/e2e`.
- `just smoke` runs `deploy/quickstart.sh` alone, on a fresh stack on port 28080.
- Each Go test package has a TestMain that calls testkit.Main; it fails the package when a registered secret appears in any log line.

## Stack rules

- Package by feature under `internal/`; `internal/app` wires the features. A lower package never imports a higher one: it appends an event or takes a function value from its caller.
- Data access uses drel. Each feature owns its models, queries and migrations in its own `migrations/` folder. Hot paths use drel's raw SQL in the same transaction.
- Every transaction on app data runs through the InApp method in `internal/db`, which sets the app for row-level security. The server connects as the parley_app role, which never bypasses row-level security.
- Every user reference in a response, event or delivery goes through the resolver in `internal/disclosure`. Never put a user's name, image or ID into a payload by hand.
- After a change to an API type or route, run `just gen`. Never edit `api/`, `sdk/client/src/gen` or `web/dashboard/src/api` by hand.
- TypeScript code calls Parley routes only through the Hey API clients that `just gen` makes.
- A new API error gets a code in `internal/app/problem.go` and a section in `docs/problems.md`.
- `sdk/`, `examples/` and `skills/` are Apache-2.0. Everything else is AGPL-3.0.

## Domain words

- app: a tenant inside one instance, with its own API key, secrets, users, channel types and channels. Avoid: tenant.
- instance: one Parley deployment: its nodes, one database, QueueBox and an object store.
- user: a person or bot inside one app, with a string ID that the customer chooses.
- channel type: the named configuration of a set of channels: features, limits and grants.
- channel: a conversation, addressed by cid, which is the type and the ID joined by a colon. Avoid: room, conversation.
- member: a user in a channel, with a channel role.
- server token: a JWT with the server claim, signed with an app secret; it acts for the customer's backend.
- user token: a JWT for one user, signed with an app secret.
- resolver: the one function that turns a stored user ID into what a viewer may see.
- disclosure level: what a viewer sees of another person in a channel. Avoid: anonymous.
- contacts: the one-way list of users whom a user may start a channel with when the app allows client channel creation only with contacts.
