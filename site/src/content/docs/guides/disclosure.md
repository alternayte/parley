---
title: Disclosure
description: Control what each member of a channel sees of the other members, by party and by stage.
---

A disclosure level is what a viewer sees of another person in a channel. Parley has three levels:

| Level    | `id` in a payload           | `name` in a payload                                 | `image`                           |
| -------- | --------------------------- | --------------------------------------------------- | --------------------------------- |
| `full`   | the user ID                 | the user's name                                     | the user's image                  |
| `alias`  | a handle such as `h_2x7...` | the alias of the party, such as Reviewer 1          | a generated image from the handle |
| `hidden` | `hidden`                    | the hidden label of the policy, such as Participant | a generic image                   |

A channel without a policy shows every member at `full` to every other member. A policy channel uses a policy
template to decide the level for each pair of members.

Every user reference in a response, a socket event, a webhook call and an export goes through the resolver. The
resolver is the one function that turns a stored user ID into what a viewer may see. When the resolver cannot decide,
it renders `hidden` and logs the error.

## Terms

- Party: a named side of a policy, for example `author`, `reviewer` or `editor`. Each member of a policy channel has
  one party.
- Stage: a step in the life of a channel, for example `review`, `decided` and `published`. A channel moves only to a
  later stage.
- Matrix: for each stage, the level at which each viewer party sees each subject party.
- Policy template: a named set of versions. Each version is one policy definition. A version does not change after
  you add it.

A member always sees themself at `full`. A member who signs is at `full` for every other member.

## Policy definition

A policy definition has these fields:

| Field           | What it holds                                                                              |
| --------------- | ------------------------------------------------------------------------------------------ |
| `parties`       | A list of `{ "name", "label" }`. A name has 1 to 32 characters of `a-z`, `0-9` and `_`.    |
| `stages`        | The stage names in order. The first stage is the stage of a new channel.                   |
| `matrix`        | Stage, then viewer party, then subject party, then a level: `full`, `alias` or `hidden`.   |
| `aliases`       | For each party, a pattern with `{n}`, for example `Reviewer {n}`.                          |
| `hidden_label`  | The name of a hidden person, for example `Participant`.                                    |
| `default_party` | The party of a member who joins without a party, or `null`.                                |
| `metadata`      | The metadata controls. See [Metadata controls](#metadata-controls).                        |
| `audiences`     | For each sender party, the lists of parties that it may send a restricted message to.      |
| `signing`       | The parties whose members may sign.                                                        |
| `name_guard`    | `off`, `warn` or `block`. See [Name guard](#name-guard).                                   |
| `server_view`   | `full` or `handles`. With `handles`, webhooks for the channel get aliases, not identities. |

The matrix must have a cell for every stage, viewer party and subject party. A cell must not go down from one stage
to the next stage. For example, a cell that is `full` in `review` cannot be `alias` in `decided`.

### Metadata controls

Each control lists its values from the least to the most disclosing.

| Control            | Values                       | Effect                                                                                        |
| ------------------ | ---------------------------- | --------------------------------------------------------------------------------------------- |
| `receipts`         | `none`, `count`, `rendered`  | `none` hides the read state of others. `count` gives `read_count`. `rendered` shows who read. |
| `typing`           | `none`, `rendered`           | `none` sends no typing events to other members.                                               |
| `presence`         | `none`, `rendered`           | `none` removes `online` from other members.                                                   |
| `reaction_authors` | `counts`, `rendered`         | `counts` shows the count of each reaction. A member still sees their own reactions.           |
| `member_list`      | `own_party_only`, `rendered` | `own_party_only` lists only the members of the viewer's party.                                |
| `edit_history`     | `none`, `auditors`           | `auditors` lets auditors read the revisions of a record message.                              |
| `timestamps`       | `hour`, `minute`, `exact`    | The precision of a time that belongs to a person whom the viewer sees below `full`.           |
| `file_names`       | `replace`, `keep`            | `replace` shows `attachment-<n>.<ext>` to every viewer but the uploader.                      |

The member list never shows a member whom the viewer sees at `hidden`.

## Presets

Parley has seven presets. A preset is a complete policy definition that you can copy into a template.

| Preset                     | Parties                              | Stages                      |
| -------------------------- | ------------------------------------ | --------------------------- |
| `peer_review_single_blind` | author, reviewer, editor             | review, decided, published  |
| `peer_review_double_blind` | author, reviewer, editor             | review, decided, published  |
| `peer_review_triple_blind` | author, reviewer, editor, office     | review, decided, published  |
| `peer_review_open`         | author, reviewer, editor             | review, decided, published  |
| `marketplace_masked`       | buyer, seller, agent                 | inquiry, ordered            |
| `recruiting_blind`         | candidate, recruiter, hiring_manager | screening, interview, offer |
| `whistleblower`            | reporter, investigator, case_manager | open, closed                |

Read the full definitions:

```sh
curl -s "$PARLEY_URL/v1/policy-presets" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN"
```

## Make a policy channel type

The examples use a server token in `$SERVER_TOKEN`. `parley token server <app_id>` prints a server token for tests.

1. Create a policy template from a preset:

   ```sh
   curl -s -X POST "$PARLEY_URL/v1/policy-templates" \
     -H "Parley-Api-Key: $PARLEY_API_KEY" \
     -H "Authorization: Bearer $SERVER_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"name": "review", "preset": "peer_review_double_blind"}'
   ```

   The answer holds the template `id` and `version` 1. To write your own policy, give `definition` and leave out
   `preset`.

2. Create a channel type that uses the template:

   ```sh
   curl -s -X POST "$PARLEY_URL/v1/channel-types" \
     -H "Parley-Api-Key: $PARLEY_API_KEY" \
     -H "Authorization: Bearer $SERVER_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"name": "review", "policy_template_id": "<template id>"}'
   ```

   Without `config`, a policy channel type gets the policy defaults: clients cannot create channels, distinct channels
   are off, and push notifications hide the content.

3. Create a channel. Give each member a party:

   ```sh
   curl -s -X POST "$PARLEY_URL/v1/channels" \
     -H "Parley-Api-Key: $PARLEY_API_KEY" \
     -H "Authorization: Bearer $SERVER_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"type": "review", "id": "m1", "members": [
           {"user_id": "ana", "party": "author"},
           {"user_id": "ben", "party": "reviewer"},
           {"user_id": "mia", "party": "editor"}]}'
   ```

   A member without a party gets the `default_party` of the policy. If the policy has no default party, Parley
   refuses the request with `party_required`.

The channel keeps a snapshot of the template version that it starts with. A new template version does not change
existing channels until you upgrade them.

To check a definition before you save it, send it to `POST /v1/policy-templates/validate`. The answer lists every
problem.

You can also declare templates and channel types in `parley.yaml`. See [Configuration](/guides/configuration/).

## What each viewer sees

In the `review:m1` channel above, with `peer_review_double_blind`:

| Viewer       | Sees ana (author) | Sees ben (reviewer) | Sees mia (editor) |
| ------------ | ----------------- | ------------------- | ----------------- |
| ana (author) | full              | alias: Reviewer 1   | full              |
| ben          | alias: Author 1   | full                | full              |
| mia (editor) | full              | full                | full              |

Other callers see these levels:

- A server token reads every member at `full`. The reference also carries the member's `party`.
- A webhook with `disclosure` set to `full` gets every member at `full`, unless the policy sets `server_view` to
  `handles`.
- A webhook with `disclosure` set to `handles`, or any webhook in a channel whose policy sets `server_view` to
  `handles`, gets every member at most as an alias. A member whom no party sees above `hidden` is `hidden`.
- An operator bridge gets every member at `full`. See [Bridges](/guides/bridges/).

A handle is stable for one user in one channel. A handle from one channel names nobody in another channel.

The channel in a response has a `policy` object for the viewer. It holds the current `stage`, the list of `stages`,
the viewer's `party` and `alias`, `signed`, `can_sign`, the `audiences` that the viewer may use, the `name_guard`
value, and `seen_as`: the level at which each party sees the viewer.

### Requests that name a person

In a policy channel, a request that names a person takes a handle of that channel, or the user ID of a member whom
the caller sees at `full`. Every other value names nobody. The caller learns nothing about whether the person
exists.

## Move a channel to a later stage

```sh
curl -s -X POST "$PARLEY_URL/v1/channels/review/m1/stage" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"stage": "decided"}'
```

A stage that is not after the current stage gets `stage_not_forward`. The members get a `channel.stage_changed`
event. Its `reason` is `stage`.

The action needs a server token, or a role with the `change_stage` grant on the channel type.

## Upgrade a channel to a new template version

1. Add a version to the template:

   ```sh
   curl -s -X POST "$PARLEY_URL/v1/policy-templates/<template id>/versions" \
     -H "Parley-Api-Key: $PARLEY_API_KEY" \
     -H "Authorization: Bearer $SERVER_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"definition": { ... }}'
   ```

2. Upgrade each channel that must use it:

   ```sh
   curl -s -X POST "$PARLEY_URL/v1/channels/review/m1/policy/upgrade" \
     -H "Parley-Api-Key: $PARLEY_API_KEY" \
     -H "Authorization: Bearer $SERVER_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{}'
   ```

   Leave out `version` to use the latest version.

An upgrade must not lower disclosure. At the current stage and every later stage, each cell, each metadata control
and `server_view` must stay the same or go up. The new version must keep every party, every stage from the current
stage on, every signing party and every audience. `name_guard` must stay as strict or get stricter. If one item goes
down, Parley refuses the upgrade with `disclosure_would_decrease`. The `errors` list names each item.

## Move a member to another party

```sh
curl -s -X PUT "$PARLEY_URL/v1/channels/review/m1/members/ben/party" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"party": "editor"}'
```

The move must not show the member at a lower level to any party, at the current stage or at a later stage. If it
does, Parley refuses it with `disclosure_would_decrease`.

## Sign

A member of a signing party can reveal themself to every member. The call needs the member's user token:

```sh
curl -s -X POST "$PARLEY_URL/v1/channels/review/m1/sign" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $USER_TOKEN"
```

Signing cannot be undone. A member of a party that is not in `signing` gets `cannot_sign`.

## Restricted messages

A sender can limit a message to some parties. Set `audience` on `POST /v1/channels/{type}/{id}/messages`:

```json
{ "text": "Note for the editor", "audience": ["editor"] }
```

The audience must be one of the lists in `audiences` for the sender's party. Only the sender and the members of the
audience parties see the message. A reply has the audience of its parent. A quote of a restricted message in a
message with another audience gets `quote_audience`.

## Name guard

The name guard checks the text of a new or edited message. It looks for the name, the email and the user ID of each
member whom the sender sees at `full` and whom some other member sees below `full`. It ignores case and accents.

- `off`: no check.
- `warn`: Parley refuses the message with `name_guard`. Send it again with `confirm_name_guard` set to `true` to send
  it.
- `block`: Parley refuses the message with `name_guard_blocked`.

## View as a member

A server token or a dashboard app admin can read channel content as one member sees it. Add `as_user` to the query:

```sh
curl -s "$PARLEY_URL/v1/channels/review/m1/messages?as_user=ana" \
  -H "Parley-Api-Key: $PARLEY_API_KEY" \
  -H "Authorization: Bearer $SERVER_TOKEN"
```

These routes take `as_user`:

- `GET /v1/channels`
- `GET /v1/channels/{type}/{id}`
- `GET /v1/channels/{type}/{id}/members`
- `GET /v1/channels/{type}/{id}/messages`
- `GET /v1/messages/{message_id}`
- `GET /v1/messages/{message_id}/replies`
- `GET /v1/search`
- `POST /v1/channels/{type}/{id}/export`

For a channel route, the user must be a member of the channel. Each use writes a `channel.view_as` row to the audit
log.

## Problems

| Code                        | When                                                                     |
| --------------------------- | ------------------------------------------------------------------------ |
| `party_required`            | A member of a policy channel has no party and the policy has no default. |
| `stage_not_forward`         | The new stage is not after the current stage.                            |
| `disclosure_would_decrease` | An upgrade or a party move would show someone at a lower level.          |
| `no_policy`                 | The channel has no policy.                                               |
| `cannot_sign`               | The member's party may not sign.                                         |
| `name_guard`                | The text may identify a hidden person; confirm to send.                  |
| `name_guard_blocked`        | The text may identify a hidden person; the policy blocks it.             |
| `quote_audience`            | The quoted message has another audience.                                 |
| `policy_template_exists`    | A template with this name exists.                                        |

See [Problems](/reference/problems/) for each code, and [API](/reference/api/) for every route.
