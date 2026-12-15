# Upgrading

`parley upgrade check` lists the releases after the running version, their migrations and their breaking changes. The
release pipeline builds its feed from the version tags and from this file: the list items under `### Breaking` of
each release section become the `breaking` entries of that release.

Upgrade one release at a time: run `parley migrate` with the image of the next release, then restart every node with
that image. See the Operate guide.

## v1.0.0-rc.1

### Breaking

- The CLI command `parley deliveries create <webhook_id> <delivery_id>` is now `parley deliveries resend <webhook_id>
  <delivery_id>`. Change scripts that send a delivery again.
- The app limits `devices_per_user` and `webhooks_per_app` now apply. Before, every app could have 25 devices for
  each user and 10 webhooks. An app with a lower limit refuses a new device or webhook above it.
- The instance setting `delivery.webhook_concurrency_per_app` now applies. Before, every node made at most 4 webhook
  calls at a time for each app.
