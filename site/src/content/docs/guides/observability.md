---
title: Observability
description: Read the logs, metrics, traces, telemetry reports and usage of a Parley instance.
---

## Logs

Each node writes JSON log lines to standard error. One line is one JSON object.

`PARLEY_LOG_LEVEL` sets the level. The default level is `info`. Set `PARLEY_LOG_LEVEL=debug` to get one line for each
request and one line for each delivery. A request line has `method`, `route`, `status` and `ms`.

```sh
PARLEY_LOG_LEVEL=debug parley serve
```

## Request IDs

Each request gets an ID. A log line that belongs to a request has the ID in `request_id`. Each answer has the same ID in
the `X-Request-Id` header.

A caller can send its own `X-Request-Id`. The node then uses that value. Use this to find the log lines of one call:

```sh
curl -H "X-Request-Id: acme-check-1" -H "Parley-Api-Key: $PARLEY_API_KEY" -H "Authorization: Bearer $SERVER_TOKEN" \
  http://localhost:8080/v1/channels
docker compose logs parley | grep acme-check-1
```

## Metrics

Each node serves Prometheus metrics at `GET /metrics` on its HTTP port. The route needs no authentication. Keep it off
the public internet.

| Metric                         | Type      | Labels                      | Meaning                                                      |
| ------------------------------ | --------- | --------------------------- | ------------------------------------------------------------ |
| `parley_connections`           | gauge     |                             | Open WebSocket connections on this node.                     |
| `parley_events_sent_total`     | counter   |                             | Events written to WebSocket connections.                     |
| `parley_send_latency_seconds`  | histogram |                             | Time of the send path.                                       |
| `parley_fanout_lag_seconds`    | gauge     |                             | Age of the newest event that the tailer delivered.           |
| `parley_resolver_seconds`      | histogram |                             | Time to resolve one view of a user.                          |
| `parley_outbox_rows_total`     | counter   | `topic`                     | Rows written to the QueueBox outbox.                         |
| `parley_deliver_results_total` | counter   | `kind`, `result`            | Results of the deliver endpoint for webhook, push and email. |
| `parley_hook_latency_seconds`  | histogram |                             | Latency of the before-send hook.                             |
| `parley_hook_failures_total`   | counter   |                             | Failures of the before-send hook.                            |
| `parley_scrub_results_total`   | counter   | `kind`, `result`            | Scrub results.                                               |
| `parley_job_runs_total`        | counter   | `job`, `result`             | Runs of the background jobs.                                 |
| `parley_dead_deliveries`       | gauge     |                             | Dead deliver rows in the QueueBox outbox.                    |
| `parley_http_request_seconds`  | histogram | `method`, `route`, `status` | HTTP requests by route pattern.                              |

The route also serves the standard `go_*` and `process_*` families of the Prometheus Go client: heap, garbage
collection, goroutines, open files and resident memory of the node.

Only nodes with the role `all` or `worker` set `parley_dead_deliveries`. An alert on a value above 0 catches deliveries
that QueueBox gave up on. See [Dead deliveries](/guides/operate/#dead-deliveries).

## OpenTelemetry

Trace and metric export is off by default.

1. Set `PARLEY_OTLP_ENDPOINT` to the base URL of an OTLP/HTTP collector, for example `http://collector:4318`. The URL
   must start with `http://` or `https://`.
2. Set `OTEL_EXPORTER_OTLP_HEADERS` if the collector needs headers, for example a token.
3. Restart the node.

The node then sends traces to `/v1/traces` and the values of `/metrics` to `/v1/metrics` every 60 seconds. The service
name is `parley`. The node ID is `service.instance.id`.

With tracing on, a log line also has `trace_id` and `span_id`. A send has one trace: the API request, its database
queries, the dispatcher and the delivery from the QueueBox outbox. A request that has a `traceparent` header continues
the trace of the caller. Probes, `/metrics` and WebSocket connections get no span. Webhook calls to customers do not
carry the trace ID.

## Telemetry reports

Telemetry reports are off by default. Set `PARLEY_TELEMETRY` to the `http` or `https` URL of a collector to turn them on.
The value `off` turns them off.

With telemetry on, one worker node posts one report per day to the URL. The report is JSON with these fields and
nothing else:

| Field                  | Meaning                                               |
| ---------------------- | ----------------------------------------------------- |
| `version`              | The Parley version of the node that sends the report. |
| `nodes`                | Nodes with a heartbeat in the last 15 seconds.        |
| `apps`                 | Apps that are not deleted.                            |
| `monthly_active_users` | Active users of all apps in the current UTC month.    |
| `messages_day`         | Messages sent in all apps on the last full UTC day.   |

The report holds no app names, no IDs and no user data.

An instance admin can read the report and send it. Run `parley login` first.

- `parley telemetry get` calls `GET /v1/admin/telemetry`. It shows whether telemetry is on, the URL, and the report as
  it is now.
- `parley telemetry send` calls `POST /v1/admin/telemetry/send`. It sends the report now and shows the HTTP status, or
  an error and the next action.

When telemetry is off, `parley telemetry send` fails with the problem `telemetry_off`. See
[Problems](/reference/problems/).

## Usage metering

The worker meters each app per UTC day. Each usage day has these fields:

| Field              | Meaning                                                                   |
| ------------------ | ------------------------------------------------------------------------- |
| `app_id`           | The app.                                                                  |
| `day`              | The UTC day, `YYYY-MM-DD`.                                                |
| `mau_new`          | Users whose first activity of the month was on this day.                  |
| `mau`              | Monthly active users from the first day of the month to this day.         |
| `peak_connections` | The most open WebSocket connections at one time, sampled each minute.     |
| `messages`         | Messages sent on this day, system messages and replies included.          |
| `storage_bytes`    | Size of the app's uploads at the end of the day. For today, the size now. |

A user is active in a month when a user token of the user authenticates in that month. The worker updates the current
day every 10 minutes.

### Usage of one app

`GET /v1/usage` returns the usage of the app of the caller in `days`, oldest first. It needs a server token, an access
token, or a dashboard account with the role `app_admin` or `app_auditor`.

- `from` is the first UTC day. The default is the first day of the current month.
- `to` is the last UTC day. The default is today.
- The range can be at most 400 days.

```sh
parley usage list --app acme --query 'from=2026-12-01&to=2026-12-15'
```

### Usage of every app

`GET /v1/admin/usage` returns the usage of every app as NDJSON: one usage day on each line, ordered by app and day. It
takes the same `from` and `to`, and `app_id` to select one app. It needs an instance admin.

```sh
parley usage list --instance --query 'from=2026-12-01&to=2026-12-31' > usage.ndjson
```
