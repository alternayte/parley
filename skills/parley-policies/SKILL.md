---
name: parley-policies
description: Design, validate and preview a Parley disclosure policy - who sees whom, by party and by stage - for blind review, masked marketplaces, recruiting or whistleblowing. Use when the user wants members of a channel to see each other under aliases or hidden, or asks about policy templates, parties, stages or the disclosure matrix.
---

# Design a disclosure policy

A disclosure level is what a viewer sees of another person in a channel:

- `full`: the user ID, the name and the image.
- `alias`: a handle and the alias of the party, for example `Seller 1`.
- `hidden`: the hidden label of the policy, for example `Participant`.

A policy has parties (the sides, for example `buyer` and `seller`), stages in order (for example `inquiry`, then
`ordered`), and a matrix: for each stage, the level at which each viewer party sees each subject party. A channel
moves only to a later stage, and a cell never goes down from one stage to the next. Full guide:
https://parley-docs.pages.dev/guides/disclosure.md

## Ask the user first

Get these answers before you write a policy. Do not guess them.

1. The parties, and the label of each party.
2. The stages, in order.
3. For each stage: what each party sees of each other party.
4. Who may move a channel to the next stage: the backend (server token) or a role.

## Set the values

```sh title="Your values"
export PARLEY_TOKEN=pk_...     # an access token with the admin scope
```

Run the commands in the `deploy` folder of a Compose host, or replace `remote` with the `parley` binary after
`parley login`.

```sh
remote() { docker compose exec -T -e PARLEY_URL=http://localhost:8080 -e PARLEY_TOKEN="$PARLEY_TOKEN" parley parley "$@"; }
```

Design in a test app, not in the production app:

```sh
APP=$(remote apps create --data '{"name":"policy-lab"}' --json | jq -r .app.id)
```

## Start from the nearest preset

The presets are `peer_review_single_blind`, `peer_review_double_blind`, `peer_review_triple_blind`,
`peer_review_open`, `marketplace_masked`, `recruiting_blind` and `whistleblower`.

```sh
remote api GET /v1/policy-presets --app "$APP" | jq '.presets[] | select(.name == "marketplace_masked") | .definition' > policy.json
jq -c '.parties, .stages, .matrix.inquiry' policy.json
```

Change the copy for the user's answers. Here the agent party sees the buyer under an alias while the deal is an
inquiry:

```sh
jq '.matrix.inquiry.agent.buyer = "alias"' policy.json > policy.next.json && mv policy.next.json policy.json
```

## Validate

The validate route lists every problem with its field. Fix each problem, then validate again.

```sh
jq '{definition: .}' policy.json | remote api POST /v1/policy-templates/validate --app "$APP" --data - | jq -e '.valid'
```

A cell that goes down at a later stage is a problem. This change must fail:

```sh
jq '{definition: (.matrix.ordered.agent.buyer = "hidden")}' policy.json |
  remote api POST /v1/policy-templates/validate --app "$APP" --data - | jq -e '.valid == false and (.problems | length) > 0'
```

## Create the template and a channel type

```sh
template=$(jq '{name: "deal", definition: .}' policy.json | remote api POST /v1/policy-templates --app "$APP" --data - | jq -r .id)
remote api POST /v1/channel-types --app "$APP" --data "{\"name\":\"deal\",\"policy_template_id\":\"$template\"}" >/dev/null
```

## Preview a channel as each member

Make a test channel with one member of each party and a few messages. Then render it as each member. Each preview
writes an audit row.

```sh
remote api POST /v1/users --app "$APP" --data '{"users":[{"id":"bo","name":"Bo Buyer"},{"id":"sal","name":"Sal Seller"},{"id":"ag","name":"Ann Agent"}]}' >/dev/null
remote api POST /v1/channels --app "$APP" --data '{"type":"deal","id":"d1","members":[{"user_id":"bo","party":"buyer"},{"user_id":"sal","party":"seller"},{"user_id":"ag","party":"agent"}]}' >/dev/null
remote api POST /v1/channels/deal/d1/messages --app "$APP" --data '{"user_id":"sal","text":"The bike is still for sale."}' >/dev/null
remote api POST /v1/channels/deal/d1/messages --app "$APP" --data '{"user_id":"bo","text":"Can you ship it?"}' >/dev/null
preview() { remote api GET "/v1/channels/deal/d1/messages?as_user=$1" --app "$APP" |
  jq -r '.items[] | select(.type == "message") | .message | "\(.user.name) [\(.user.level)]: \(.text)"'; }
preview bo
preview ag
```

Check each view against the user's answers. Here `bo` must not see the seller's name before the order:

```sh
! preview bo | grep -q "Sal Seller"
```

## Move to the next stage

```sh
remote api POST /v1/channels/deal/d1/stage --app "$APP" --data '{"stage":"ordered"}' >/dev/null
preview bo | grep -q "Sal Seller"
```

## Change a policy in production

A template is versioned. A new version does not change existing channels until you upgrade each one, and an upgrade
must not lower disclosure at the current stage or later.

1. `POST /v1/policy-templates/{template_id}/versions` with the new definition.
2. `POST /v1/channels/{type}/{id}/policy/upgrade` for each channel that must use it.

Keep the final policy in `parley.yaml` and apply it with `parley plan` and `parley apply`, so the change is reviewed.

## Rules

- Never put a real name, email address or phone number into message text, channel names or `custom` of a policy
  channel. The name guard of the policy warns or blocks, but only for message text.
- Never lower a level to fix a mistake in a live channel. Create a new channel instead.
