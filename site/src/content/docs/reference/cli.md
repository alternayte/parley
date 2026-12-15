---
title: CLI
description: The commands of the parley binary, for the server and for remote work against an instance.
---

The `parley` binary has two kinds of commands:

- Server commands run on a node or next to the database. They read the `PARLEY_*` environment variables. See
  [Configuration](/guides/configuration/).
- Remote commands talk to an instance over HTTP. They use the login of `parley login`.

Print the full list:

```sh
parley help
```

## Server commands

| Command                                                                                             | What it does                                                                                                                                                                          |
| --------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `parley serve [--role api\|worker\|all]`                                                            | Runs a node. `--role` overrides `PARLEY_ROLE`.                                                                                                                                        |
| `parley migrate`                                                                                    | Applies the database migrations with `PARLEY_OWNER_DATABASE_URL`.                                                                                                                     |
| `parley openapi [--out dir]`                                                                        | Writes the OpenAPI document and the JSON Schemas. It needs no database. Without `--out`, it prints the document.                                                                      |
| `parley doctor [--json] [--check name,...]`                                                         | Runs every check of the instance and prints pass or fail with a reason.                                                                                                               |
| `parley admin create-user <email> [--instance-admin=false]`                                         | Makes a dashboard account. It reads the password from `PARLEY_ADMIN_PASSWORD` or standard input. The account is an instance admin by default.                                         |
| `parley admin reset-password <email>`                                                               | Prints a password reset link.                                                                                                                                                         |
| `parley admin grant <email> <role> [--app <id>]`                                                    | Gives a dashboard role to an account. With `--app`, the role applies to that app.                                                                                                     |
| `parley admin revoke <email> [--app <id>]`                                                          | Removes a dashboard role. Without `--app`, it removes the instance role.                                                                                                              |
| `parley admin setup-link <email>`                                                                   | Prints a one-time setup link.                                                                                                                                                         |
| `parley app create <name>`                                                                          | Makes an app and prints its ID, name, API key and secret as JSON.                                                                                                                     |
| `parley app list`                                                                                   | Lists the apps: ID, status, API key and name.                                                                                                                                         |
| `parley app rotate-secret <id>`                                                                     | Adds a new app secret and prints it. Move token signing to the new secret, then revoke the old one in the dashboard.                                                                  |
| `parley app export <id\|name> --out <dir> [--with-keys --key-file <path>]`                          | Writes one app to a new folder. See [Operate](/guides/operate/).                                                                                                                      |
| `parley app import --from <dir> --key-file <path>`                                                  | Loads an app export into this instance.                                                                                                                                               |
| `parley record verify <cid> --app <id>`                                                             | Checks the hash chain and the anchors of a record channel.                                                                                                                            |
| `parley record verify --export <dir> [--public-key <base64>]`                                       | Checks an unpacked full export offline. See [Records](/guides/records/).                                                                                                              |
| `parley record public-key`                                                                          | Prints the public anchor key.                                                                                                                                                         |
| `parley backup --out <dir>`                                                                         | Dumps the database, the object store and the key files into a new folder. It needs `PARLEY_ADMIN_DATABASE_URL`.                                                                       |
| `parley restore --from <dir> [--verify] [--json]`                                                   | Loads a backup into an empty database and store. `--verify` compares every table and object with the backup.                                                                          |
| `parley upgrade check [--feed url\|path\|-] [--current version] [--json]`                           | Lists the newer releases, their migrations and their breaking changes.                                                                                                                |
| `parley dispatch reset`                                                                             | Sets every dispatcher cursor to now. Use it after a restore or a moved cluster. It needs the owner connection.                                                                        |
| `parley secrets rotate-master --new-key <base64>` or `--new-key-file <path>`                        | Wraps all data keys under a new master key.                                                                                                                                           |
| `parley secrets rotate-master --generate`                                                           | Prints a new random master key and changes nothing.                                                                                                                                   |
| `parley token user <app_id> <user_id> [--ttl 1h]`                                                   | Prints a user token for tests.                                                                                                                                                        |
| `parley token server <app_id>`                                                                      | Prints a server token for tests.                                                                                                                                                      |
| `parley token access --name <name> --scopes read,write,... [--app <id>] [--kind agent] [--days 90]` | Prints a new access token (`pk_`) for the remote CLI, the API and MCP, without the dashboard. Leave out `--app` for an instance token. The audit log records it with the actor `cli`. |
| `parley audit purge --app <id> --before <date>`                                                     | Deletes the audit rows of an app that are older than the date. It needs the owner connection.                                                                                         |
| `parley version`                                                                                    | Prints the version.                                                                                                                                                                   |

The doctor checks are `master_key`, `database`, `database_roles`, `row_level_security`, `migrations`,
`queuebox_schema`, `event_tailer`, `dispatch_cursors`, `smtp`, `push_providers`, `queuebox` and `object_store`. Use
`--check` to report only some of them:

```sh
parley doctor --check migrations,queuebox
```

## Log in

The remote commands need a login. A login is a context: a URL, an access token and an optional default app.

### Log in with the dashboard

1. Run `parley login` with the URL of the instance:

   ```sh
   parley login https://chat.acme.test
   ```

2. Open the link that the command prints, in a browser where you are signed in to the dashboard.
3. Approve the code that the command prints.

The command waits for the approval. Then it stores the access token.

### Log in with an access token

Make an access token in the dashboard, or with `parley tokens create`. Give it to `parley login`:

```sh
parley login https://chat.acme.test --token-file token.txt --context acme --app acme
```

`--token <pk_...>` takes the token as an argument. `--token -` reads it from standard input. Prefer `--token-file` or
`--token -`, so that the token does not go into the shell history.

The command checks the token against the instance before it stores it.

### Contexts

`parley login` stores each login as a context. The name is `--context`, or the host of the URL. The last login becomes
the current context.

```sh
parley context list
parley context use acme --app acme
parley logout --context acme
```

- `parley context list` marks the current context with `*`.
- `parley context use <name>` makes a context current. `--app` sets its default app.
- `parley logout` forgets the current context, or the one that `--context` names.

The CLI keeps the contexts in `parley/cli.json` in the user configuration folder, with file mode 0600. Set
`PARLEY_CLI_CONFIG` to use another file.

Set `PARLEY_URL` and `PARLEY_TOKEN` to work without a stored login, for example in CI. The CLI uses them when both are
set and the command has no `--context` flag.

## Remote commands

| Command                                                           | Routes                                                                                   |
| ----------------------------------------------------------------- | ---------------------------------------------------------------------------------------- |
| `parley apps <create\|get\|list\|update> [id]`                    | `/v1/apps`                                                                               |
| `parley channel-types <create\|delete\|get\|list\|update> [name]` | `/v1/channel-types`                                                                      |
| `parley channels <create\|delete\|get\|list\|update> [type:id]`   | `/v1/channels`                                                                           |
| `parley users <create\|delete\|get\|update> [id]`                 | `/v1/users`                                                                              |
| `parley webhooks <create\|delete\|get\|list\|update> [id]`        | `/v1/webhooks`                                                                           |
| `parley policies <create\|get\|list\|update> [id]`                | `/v1/policy-templates`. `update` adds a new version.                                     |
| `parley tokens <create\|delete\|list> [id]`                       | `/v1/tokens`                                                                             |
| `parley deliveries list <webhook_id>`                             | The deliveries of a webhook. With `--dead`, the dead deliveries of the instance instead. |
| `parley deliveries resend <webhook_id> <delivery_id>`             | Sends a delivery again.                                                                  |
| `parley audit list [--query ...] [--instance]`                    | The audit log of the app. `--instance` reads the instance rows.                          |
| `parley usage list [--query from=YYYY-MM-DD&to=YYYY-MM-DD]`       | The usage of the app per day. `--instance` prints every app as NDJSON.                   |
| `parley telemetry <get\|send>`                                    | Shows the telemetry state and report, or sends the report now.                           |
| `parley api <METHOD> </path>`                                     | Calls any route and prints the answer as the server sends it.                            |
| `parley plan`, `parley apply`, `parley export`                    | Configuration as code. See [Configuration](/guides/configuration/).                      |
| `parley mcp`                                                      | Serves the MCP tools over standard input and output.                                     |

The resource commands take these flags:

| Flag                      | Meaning                                                                                   |
| ------------------------- | ----------------------------------------------------------------------------------------- |
| `--data <json>\|@file\|-` | The request body: inline JSON, a file, or standard input. `create` and `update` need it.  |
| `--query <k=v&...>`       | A URL query to add to the route.                                                          |
| `--app <app>`             | The app: an ID, a name or an API key. It overrides the default app of the context.        |
| `--context <name>`        | The context to use instead of the current one.                                            |
| `--json`                  | Print the answer as JSON. An error prints the problem details as JSON on standard output. |
| `--dry-run`               | Print the request and send nothing. It applies to commands that change data.              |
| `--yes`                   | Delete without a question. A delete needs `--yes` when standard input is not a terminal.  |

Flags and arguments can come in any order.

### Examples

```sh
parley channel-types list --app acme
parley users create --app acme --data '{"users":[{"id":"ana"},{"id":"ben"}]}'
parley channels get messaging:general --app acme --json
parley webhooks create --app acme --dry-run --data '{"url":"https://hooks.acme.test/parley"}'
parley api GET /v1/apps
```

### Output

Without `--json`, a list prints one line for each item, and an object prints `key: value` lines. An error prints the
detail, the problem code and the next action to standard error.

With `--json`, the command prints the answer as the server sends it. `parley api` always prints the raw answer.

With `--dry-run`, the command prints the request that it would send:

```json
{
  "dry_run": true,
  "request": {
    "method": "POST",
    "url": "https://chat.acme.test/v1/webhooks",
    "body": { "url": "https://hooks.acme.test/parley" }
  }
}
```

### Exit codes

| Code | Meaning                                                                 |
| ---- | ----------------------------------------------------------------------- |
| `0`  | The command succeeded.                                                  |
| `1`  | A server command failed, or `parley doctor` found a failed check.       |
| `2`  | Usage error, or the server refused the request with another 4xx status. |
| `3`  | Not found (HTTP 404).                                                   |
| `4`  | Conflict (HTTP 409 or 412).                                             |
| `5`  | Permission (HTTP 401 or 403).                                           |
| `6`  | Server error (HTTP 5xx), or the server cannot be reached.               |

See [Problems](/reference/problems/) for the problem codes.

## MCP server

`parley mcp` serves the Parley MCP tools over standard input and output. It uses the login of `parley login`.
`--context` selects a context.

```sh
parley mcp --context acme
```

The tools are:

| Tool              | What it does                                                                                                  |
| ----------------- | ------------------------------------------------------------------------------------------------------------- |
| `search_api`      | Finds API operations by words and returns short signatures.                                                   |
| `call_api`        | Calls one API operation by ID with JSON input.                                                                |
| `plan_config`     | Lists what a `parley.yaml` configuration, as JSON, would change.                                              |
| `apply_config`    | Applies a `parley.yaml` configuration in one transaction. Without `confirm`, it returns the plan only.        |
| `validate_policy` | Checks a disclosure policy definition and lists every problem.                                                |
| `preview_policy`  | Shows a channel and its history as one member sees it. The view goes into the audit log.                      |
| `deliveries`      | Lists the deliveries of a webhook, or the dead deliveries of the instance. It sends one again with `confirm`. |
| `doctor`          | Reports the version, the migrations and the health of each dependency of the instance.                        |
| `usage`           | Reads usage per UTC day for an app or for every app.                                                          |
| `audit_query`     | Lists audit rows of an app or of the instance, newest first, with filters.                                    |
