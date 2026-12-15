---
title: Parley
description: In-app messaging that you host yourself.
---

Parley is an in-app messaging server that you host yourself. It gives your app 1:1 and group chat, history, unread
counts, reactions, threads, uploads and realtime delivery over WebSocket.

One `parley` binary is the API, the WebSocket endpoint, the dashboard and the operator command line. It runs with
PostgreSQL and the QueueBox companion.

## What makes Parley different

- **Disclosure levels.** A channel type can hide who a person is from other members: by alias, by party, or fully.
  The server applies the level to every response, event, webhook and export.
- **Records.** A record channel keeps an append-only, hash-chained log that an auditor can check offline.
- **Agent first.** Every feature has an API route, a command, and an error with one next action.

## Start

- [Run Parley with Docker Compose](/quickstart/compose/)
- [Run Parley on Kubernetes](/quickstart/kubernetes/)
- [Add chat to a web page](/examples/plain-html/)

## Licence

The server is under the GNU Affero General Public License v3.0. The SDKs and the examples are under the Apache
License 2.0, so the code that you put in your app carries no copyleft. The Enterprise features in `ee/` have their own
licence.
