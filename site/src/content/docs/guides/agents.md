---
title: Coding agents
description: Give a coding agent the Parley docs, the Agent Skills and the MCP server, with an access token of its own.
---

A coding agent can install, integrate, configure and operate Parley through the same API as the dashboard. It needs
three things: the docs as Markdown, the Agent Skills, and an access token.

## Docs as Markdown

Every page of this site is also served as Markdown. Add `.md` to the path, for example
`/guides/webhooks.md`, or send `Accept: text/markdown`. Two files list the pages:

- `/llms.txt`: the title, the link and one line for each page.
- `/llms-full.txt`: every page in one file.

## Agent Skills

The folder `skills/` of the repository holds five skills under the Apache License 2.0. CI runs the commands of each skill on a fresh Compose stack,
with no agent.

| Skill                        | What it does                                                                     |
| ---------------------------- | -------------------------------------------------------------------------------- |
| `parley-install`             | Installs Parley with Compose or on Kubernetes, and makes the first access token. |
| `parley-integrate`           | Creates an app, signs tokens, upserts users, embeds the widget, adds webhooks.   |
| `parley-policies`            | Designs, validates and previews a disclosure policy.                             |
| `parley-migrate-from-stream` | Maps Stream Chat to Parley and imports the data so that a rerun makes no copies. |
| `parley-operate`             | Checks, upgrades, backs up, tests a restore, rotates the master key, scales.     |

Install them for Claude Code, for all projects of the user:

```sh title="Install"
git clone --depth 1 https://github.com/alternayte/parley.git /tmp/parley && mkdir -p ~/.claude/skills && cp -R /tmp/parley/skills/* ~/.claude/skills/
```

For another agent, copy the folders of `skills/` into the skills folder of that agent. Each skill is one folder with
a `SKILL.md` file.

## An access token for the agent

Give the agent its own access token with only the scopes that its work needs. Make it in the dashboard, or on a node:

```sh title="Token"
parley token access --name my-agent --kind agent --scopes read,write --days 30
```

Add `--app <app_id>` to limit the token to one app. The audit log records each action of the token with its name.
Revoke it with `parley tokens delete <id>` or in the dashboard.

## MCP server

Each instance serves MCP over Streamable HTTP at `/mcp`. The tools see only what the token's scopes allow. Writes that
delete data, rotate keys, change a stage or erase a user need `confirm: true`; without it the tool returns the plan.

Add it to Claude Code:

```sh title="MCP"
claude mcp add --transport http parley https://chat.example.com/mcp --header "Authorization: Bearer $PARLEY_TOKEN"
```

`parley mcp` serves the same tools over standard input and output, with the login of `parley login`.
