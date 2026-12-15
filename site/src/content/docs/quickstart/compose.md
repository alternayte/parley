---
title: Docker Compose
description: Run Parley, PostgreSQL and QueueBox on one machine and send a first message.
sidebar:
  order: 1
---

You need Docker with Compose 2.20 or later.

## Start the stack

```sh
git clone https://github.com/alternayte/parley.git
cd parley/deploy
docker compose up -d --wait
```

The first start makes random passwords and keys in a Docker volume. Node 1 serves the dashboard and the API on
`http://localhost:8080`. Node 2 serves the API on `http://localhost:8090`.

## Send a first message

```sh
sh quickstart.sh
```

The script makes an app named `quickstart` with two users, `ana` and `ben`. It sends a message as `ana` and reads it
as `ben`.

## Open the dashboard

Get the one-time setup link:

```sh
docker compose logs parley | grep setup
```

1. Open the link.
2. Set a password for `admin@example.com`.
3. Sign in.
4. Create an app. Copy the API key and the app secret. The dashboard shows the secret only once.

## Next steps

- [Add chat to a web page](/examples/plain-html/)
- [Connect your backend with webhooks](/guides/webhooks/)
- [Choose what members see of each other](/guides/disclosure/)

## Stop the stack

`docker compose down` stops the stack and keeps the data. `docker compose down -v` also deletes the data.
