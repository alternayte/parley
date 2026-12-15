---
title: Records
description: Keep every event of a channel in a hash chain, sign its head, and prove it with an export.
---

A record channel keeps every event in an append-only log. Each row of the log holds the SHA-256 hash of the row
before it, so the rows form a hash chain. The instance signs the head of each chain with an Ed25519 key. An auditor
can check the chain on the server, or offline from an export.

## What a record channel keeps

The record log has one row for each of these events:

`channel_opened`, `member_joined`, `member_left`, `party_assigned`, `message_posted`, `message_revised`,
`message_retracted`, `reaction_added`, `reaction_removed`, `stage_changed`, `member_signed`, `policy_upgraded`,
`legal_hold_set`, `legal_hold_released`.

A row names a person by a subject ID, such as `s_` and 22 characters, not by the user ID. Each subject has its own
content key. Parley encrypts the text, the attachment names and `custom` of a message with the key of the author.
System messages and server actions use the subject `s_system`.

A record channel refuses changes that remove events:

- A hard delete of a message gets `record_channel`. A delete without `hard` keeps the message in the log for
  auditors.
- A truncate gets `record_channel`.

To remove the content of one person, erase the user with `DELETE /v1/users/{user_id}`. Parley then destroys the
subject's content key. The chain stays valid, and nothing that remains links the subject to the user.

A record channel without activity for `record_retention_days` of its channel type loses the content keys of its
subjects. A legal hold skips the channel.

## Make a record channel type

Set `record` to `true` when you create the channel type. You cannot change `record` later.

```sh
curl -s -X POST "$PARLEY_URL/v1/channel-types" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"name": "case", "record": true}'
```

A record channel type can also have a policy template. See [Disclosure](/guides/disclosure/).

An access token needs the `records` scope to read the content of a record channel.

## The hash chain

The first row has `rseq` 1. Its `prev_hash` is 32 zero bytes. The hash of each row is:

```text
SHA-256( prev_hash || canonical_json(row) )
```

`canonical_json(row)` is the RFC 8785 JSON of these columns of the row: `app_id`, `cid`, `rseq`, `kind`,
`subject_id`, `target_subject_id`, `message_id`, `revision`, `ciphertext`, `nonce`, `audience`, `data` and
`created_at`. Binary columns are base64. `created_at` has the form `2006-01-02T15:04:05.000000Z`.

The chain check fails at the first row where:

- an `rseq` is missing,
- `prev_hash` is not the hash of the row before, or
- the row does not match its hash.

## Anchors

An anchor is an Ed25519 signature over the head of a chain: the app, the cid, the `rseq` and the hash of the last
row, and the time of the signature. The instance anchor key signs it.

Parley signs an anchor at these times:

- Once a day, for each record channel whose head changed since its last anchor.
- When an export asks for the record log.
- When a legal hold on the channel is set or released.

Set the anchor key on every node with one of these environment variables:

- `PARLEY_ANCHOR_KEY`: the base64 of 32 random bytes.
- `PARLEY_ANCHOR_KEY_FILE`: a file that holds that value.

Without an anchor key, a node signs no anchors. The Compose stack makes a key on the first start.

Print the public key that checks the anchors:

```sh
parley record public-key
```

Give this key to auditors. They need it to check an export offline.

An app that you import from another instance keeps its anchors. The chain check reports the public keys of the other
instance in `foreign_keys`. Compare them with the output of `parley record public-key` on that instance.

## Check a chain on the server

With the API, as a server token or a dashboard auditor:

```sh
curl -s "$PARLEY_URL/v1/channels/case/c1/record/verify" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN"
```

The answer is a chain report:

```json
{
  "cid": "case:c1",
  "rows": 42,
  "head": "9f2c...",
  "anchors": 3,
  "valid": true
}
```

When the chain breaks, `valid` is `false`, `broken_rseq` is the first bad row and `reason` says what is wrong.

With the CLI, on a node with the `PARLEY_*` environment variables:

```sh
parley record verify case:c1 --app <app id>
```

In the Compose stack, run it in the `parley` container:

```sh
docker compose exec parley sh /etc/parley/env.sh record verify case:c1 --app <app id>
```

The command prints the chain report. It exits with an error when the chain breaks. Add `--public-key <base64>` to
check the anchors with another key.

## Export a channel

An export is a job. It makes a ZIP file with these files:

| File                | What it holds                                                      |
| ------------------- | ------------------------------------------------------------------ |
| `transcript.ndjson` | The channel and its messages, one JSON object per line.            |
| `transcript.html`   | The same transcript as one HTML file.                              |
| `record_log.ndjson` | The raw record log. Only with `include_record`.                    |
| `anchors.ndjson`    | The anchors of the channel. Only with `include_record`.            |
| `SHA256SUMS`        | The SHA-256 hash of each other file, in the format of `sha256sum`. |

1. Start the export:

   ```sh
   curl -s -X POST "$PARLEY_URL/v1/channels/case/c1/export" \
     -H "Parley-Api-Key: $PARLEY_API_KEY" \
     -H "Authorization: Bearer $SERVER_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"view": "full", "include_record": true}'
   ```

   The answer holds the export `id` and `status` `pending`.

2. Read the state of the job until `status` is `done`:

   ```sh
   curl -s "$PARLEY_URL/v1/exports/<export id>" \
     -H "Parley-Api-Key: $PARLEY_API_KEY" \
     -H "Authorization: Bearer $SERVER_TOKEN"
   ```

   A done job has `download`, a signed URL, and `expires_at`. A failed job has `error`.

3. Download the ZIP within 1 hour:

   ```sh
   curl -s -o export.zip "<download URL>"
   ```

   The link needs no other credentials. After 1 hour it gets `export_link_invalid`. Read the job again for a new
   link.

The export body takes these fields:

- `view`: `full` or `member`. `full` shows every person at `full` and needs a server token, an auditor, or a user
  with the `export_channel` grant. `member` shows the channel as one member sees it. It needs a server token and
  `as_user` in the query.
- `include_record`: add `record_log.ndjson` and `anchors.ndjson`. It works only with `view` `full` in a record
  channel.

A full export of a record channel also holds the revisions of each message, when the policy of the channel sets
`edit_history` to `auditors` or the channel has no policy.

Each export writes a `channel.exported` row to the audit log.

`GET /v1/users/{user_id}/export` exports the data of one user in the same way. Read its state with
`GET /v1/exports/{export_id}`.

## Check an export offline

1. Unpack the ZIP into a folder:

   ```sh
   mkdir export && cd export && unzip ../export.zip
   ```

2. Check the files against `SHA256SUMS`:

   ```sh
   sha256sum -c SHA256SUMS
   ```

3. Check the chain and the anchors with the instance public key:

   ```sh
   parley record verify --export . --public-key <base64 public key>
   ```

`parley record verify --export` checks every file against `SHA256SUMS` first. Then it recomputes the hash chain of
`record_log.ndjson` and checks each anchor in `anchors.ndjson`. It needs no database. It prints the chain report and
exits with an error when a check fails.

## Read the revisions of a message

An auditor can read every revision of a record message:

```sh
curl -s "$PARLEY_URL/v1/messages/<message id>/revisions" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN"
```

The policy of the channel must set `edit_history` to `auditors`, or the channel must have no policy. Each read
writes a `record.revisions_read` row to the audit log.

## Problems

| Code                  | When                                                                |
| --------------------- | ------------------------------------------------------------------- |
| `not_record_channel`  | The route needs a record channel.                                   |
| `record_channel`      | The change would remove an event from a record channel.             |
| `export_link_invalid` | The download link is wrong or older than 1 hour.                    |
| `forbidden`           | The caller is not a server token or an auditor, or lacks the scope. |

See [Problems](/reference/problems/), [CLI](/reference/cli/) and [API](/reference/api/).
