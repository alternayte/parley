---
name: parley-install
description: Install a self-hosted Parley instance with Docker Compose or on Kubernetes, check it, make the first dashboard account and an access token for the remote CLI. Use when the user asks to install, deploy, set up or try Parley.
---

# Install Parley

Parley is one server binary that runs with PostgreSQL 17 and QueueBox. Choose the install:

- Docker Compose: one machine, for a trial or a small instance. Follow the steps below.
- Kubernetes: follow the Kubernetes quickstart word for word:
  https://parley-docs.pages.dev/quickstart/kubernetes.md. Then use the commands in this skill with
  `kubectl exec -i deploy/parley -c parley -- parley` in place of the `parley` function below.

You need Docker with Compose v2, `git` and `curl`.

## Set the values

Ask the user for the email address and the password of the first dashboard account. Do not invent them.

```sh title="Your values"
export PARLEY_ADMIN_EMAIL=admin@example.com      # the first dashboard account
export PARLEY_ADMIN_PASSWORD='a long password'   # at least 12 characters
export PARLEY_URL=http://localhost:8080          # node 1; PARLEY_PORT changes the port
```

## Start the stack

```sh
git clone https://github.com/alternayte/parley.git
cd parley/deploy
docker compose up -d --wait
```

The first start makes random passwords and keys in the Docker volume `secrets`. The volume holds the master key. Back
it up: without it, nobody can read the app secrets in the database.

Every `parley` command below runs in the container of node 1, with the node environment:

```sh
parley() { docker compose exec -T parley sh /etc/parley/env.sh "$@"; }
```

## Check the instance

`parley doctor` runs every check. Every line must say `pass`. A `FAIL` line gives the reason. With `--json`, the
answer also has the version and the pending migrations.

```sh
parley doctor
sh quickstart.sh
```

`quickstart.sh` makes an app named `quickstart` with two users, sends a message as one user and reads it as the other.

## Make the first dashboard account

The account is an instance admin. The command reads the password from standard input.

```sh
printf '%s\n' "$PARLEY_ADMIN_PASSWORD" | parley admin create-user "$PARLEY_ADMIN_EMAIL"
```

The dashboard is at `$PARLEY_URL`. To send a one-time setup link instead of a password, run
`parley admin setup-link <email>`.

## Make an access token for the remote CLI

An access token (`pk_` prefix) authenticates the remote CLI, the API and the MCP server. Give an agent token only the
scopes that its work needs: `read`, `write`, `admin`, `records`, `audit`. Add `--app <app_id>` for a token of one app.

```sh
PARLEY_TOKEN=$(parley token access --name install-agent --scopes read,write,admin --days 30)
export PARLEY_TOKEN
```

The token is shown once. Store it where the user keeps secrets. Never write it into a file in the repository.

The remote CLI reads `PARLEY_URL` and `PARLEY_TOKEN`. In the container, node 1 is at `http://localhost:8080`:

```sh
remote() { docker compose exec -T -e PARLEY_URL=http://localhost:8080 -e PARLEY_TOKEN="$PARLEY_TOKEN" parley parley "$@"; }
remote api GET /v1/admin/status | grep -q '"version"'
```

With the `parley` binary on the user's machine, run `parley login "$PARLEY_URL" --token -` and paste the token instead.

## Next

- Operate the instance: the skill `parley-operate`.
- Connect an app: the skill `parley-integrate`.
- Stop the stack with `docker compose down`. `docker compose down -v` also deletes the data and the keys.
