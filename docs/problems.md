# Problem types

Every error of the Parley API is an RFC 9457 problem with the media type `application/problem+json`.

A problem body has these members:

- `type`: a URI from the sections below.
- `title`: a short summary of the problem type.
- `status`: the HTTP status.
- `detail`: what went wrong in this request.
- `code`: a stable name for the problem type. Use it in code.
- `field`: the request field that caused the problem, when there is one.
- `next_action`: what to do next.
- `errors`: the validation errors, when there are some.

Each code below has its own section, so the `type` URI links to it.

## access-denied

- Code: `access_denied`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#access-denied`
- Status: 403
- Title: The login request was denied
- Next action: Run parley login again and approve the new code in the dashboard.

## authorization-pending

- Code: `authorization_pending`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#authorization-pending`
- Status: 400
- Title: The login waits for approval
- Next action: Approve the code in the dashboard page that parley login printed, then poll again after the interval.

## blocklist-blocked

- Code: `blocklist_blocked`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#blocklist-blocked`
- Status: 400
- Title: A blocklist refuses the text
- Next action: Remove the blocked words from the text and send it again.

## blocklist-in-use

- Code: `blocklist_in_use`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#blocklist-in-use`
- Status: 409
- Title: A channel type uses the blocklist
- Next action: Remove the blocklist from the blocklists of each channel type first.

## cannot-sign

- Code: `cannot_sign`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#cannot-sign`
- Status: 403
- Title: The party of the member may not sign
- Next action: Add the party to signing in a new policy version, then upgrade the channel.

## channel-frozen

- Code: `channel_frozen`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#channel-frozen`
- Status: 403
- Title: The channel is frozen
- Next action: Unfreeze the channel with a server token or a user who has the freeze_channel grant.

## channel-type-exists

- Code: `channel_type_exists`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#channel-type-exists`
- Status: 409
- Title: A channel type with this name exists
- Next action: Use another name, or update the existing type.

## channel-type-in-use

- Code: `channel_type_in_use`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#channel-type-in-use`
- Status: 409
- Title: The channel type has channels
- Next action: Delete the channels of this type first.

## conflict

- Code: `conflict`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#conflict`
- Status: 409
- Title: The request conflicts with the current state
- Next action: Read the resource again and send a request that fits its current state.

## disclosure-would-decrease

- Code: `disclosure_would_decrease`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#disclosure-would-decrease`
- Status: 409
- Title: The change would show someone at a lower level
- Next action: Keep every level the same or higher at the current and later stages; errors lists each item that goes down.

## distinct-refused

- Code: `distinct_refused`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#distinct-refused`
- Status: 400
- Title: The channel type does not allow distinct channels
- Next action: Create the channel with an ID, or use a type that allows distinct channels.

## expired-token

- Code: `expired_token`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#expired-token`
- Status: 400
- Title: The login request expired or was used
- Next action: Run parley login again for a new code.

## export-link-invalid

- Code: `export_link_invalid`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#export-link-invalid`
- Status: 403
- Title: The download link is not valid
- Next action: Read the export again with getExport for a new link. A link works for 1 hour after the export is done.

## file-type-refused

- Code: `file_type_refused`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#file-type-refused`
- Status: 415
- Title: The channel type does not allow this file type
- Next action: Upload a file of an allowed type, or add the type to allowed_mime_types of the channel type.

## forbidden

- Code: `forbidden`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#forbidden`
- Status: 403
- Title: The action is not allowed
- Next action: Use a token whose user or role has the grant for this action.

## hook-rejected

- Code: `hook_rejected`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#hook-rejected`
- Status: 422
- Title: The before-send hook refused the message
- Next action: Change the message as the detail says, or ask the app owner why the hook refuses it.

## idempotency-reuse

- Code: `idempotency_reuse`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#idempotency-reuse`
- Status: 422
- Title: The idempotency key was used with another body
- Next action: Use a new Idempotency-Key for a new request.

## internal

- Code: `internal`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#internal`
- Status: 500
- Title: The server failed
- Next action: Send the request again. If it fails again, give the request ID to the operator.

## invalid-delete-mode

- Code: `invalid_delete_mode`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#invalid-delete-mode`
- Status: 400
- Title: The delete mode is not known
- Next action: Send mode hard or anonymize, or leave it out to use the app setting on_user_delete.

## last-secret

- Code: `last_secret`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#last-secret`
- Status: 409
- Title: The app needs one active secret
- Next action: Add a new secret first, then revoke this one.

## legal-hold

- Code: `legal_hold`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#legal-hold`
- Status: 409
- Title: A legal hold applies
- Next action: Release the legal hold first, with a server token or an app admin.

## licence-invalid

- Code: `licence_invalid`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#licence-invalid`
- Status: 400
- Title: The licence key does not verify
- Next action: Send the key exactly as the licence issuer sent it, or ask the issuer for a new key.

## message-too-long

- Code: `message_too_long`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#message-too-long`
- Status: 400
- Title: The message text is too long
- Next action: Shorten the text, or raise max_message_length on the channel type.

## method-not-allowed

- Code: `method_not_allowed`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#method-not-allowed`
- Status: 405
- Title: The method is not allowed
- Next action: Use a method that the route lists in the API reference.

## name-guard

- Code: `name_guard`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#name-guard`
- Status: 409
- Title: The text may identify a hidden participant
- Next action: Remove the name from the text, or send it again with confirm_name_guard set to true.

## name-guard-blocked

- Code: `name_guard_blocked`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#name-guard-blocked`
- Status: 409
- Title: The text may identify a hidden participant
- Next action: Remove the name from the text and send it again.

## no-policy

- Code: `no_policy`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#no-policy`
- Status: 400
- Title: The channel has no disclosure policy
- Next action: Use a channel of a type with a policy template.

## not-contact

- Code: `not_contact`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#not-contact`
- Status: 403
- Title: A member is not a contact of the creator
- Next action: Add the user to the creator's contacts with PUT /v1/users/{user_id}/contacts, or create the channel with a server token.

## not-found

- Code: `not_found`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#not-found`
- Status: 404
- Title: The resource does not exist
- Next action: Check the ID in the path. Create the resource first if it does not exist.

## not-member

- Code: `not_member`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#not-member`
- Status: 404
- Title: The channel does not exist or the user is not a member
- Next action: Add the user to the channel with a server token.

## not-record-channel

- Code: `not_record_channel`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#not-record-channel`
- Status: 400
- Title: The channel is not a record channel
- Next action: Use a channel of a channel type with record set to true.

## party-required

- Code: `party_required`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#party-required`
- Status: 400
- Title: A member of a policy channel needs a party
- Next action: Give each member a party of the channel's policy, or set default_party in the policy.

## payload-too-large

- Code: `payload_too_large`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#payload-too-large`
- Status: 413
- Title: The request body is too large
- Next action: Send a smaller body.

## policy-template-exists

- Code: `policy_template_exists`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#policy-template-exists`
- Status: 409
- Title: A policy template with this name exists
- Next action: Use another name, or add a version to the existing template.

## quote-audience

- Code: `quote_audience`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#quote-audience`
- Status: 409
- Title: A restricted message cannot be quoted here
- Next action: Quote the message only in a message with the same audience.

## rate-limited

- Code: `rate_limited`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#rate-limited`
- Status: 429
- Title: Too many requests
- Next action: Wait for the time in Retry-After, then send the request again.

## record-channel

- Code: `record_channel`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#record-channel`
- Status: 409
- Title: A record channel keeps every event
- Next action: Delete the message without hard; to remove content, erase the user. Use a standard channel type for content that may be removed.

## resync-required

- Code: `resync_required`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#resync-required`
- Status: 409
- Title: The sync cursor is too old or too far behind
- Next action: Reload the channel list and the history, then sync with the cursor of the next connection.ok.

## scrub-refused

- Code: `scrub_refused`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#scrub-refused`
- Status: 415
- Title: The file cannot be cleaned of its metadata
- Next action: Remove the parts that the detail names, or upload another file type.

## slow-down

- Code: `slow_down`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#slow-down`
- Status: 400
- Title: The CLI polls too fast
- Next action: Wait 5 seconds more between polls.

## slow-mode

- Code: `slow_mode`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#slow-mode`
- Status: 429
- Title: The channel is in slow mode
- Next action: Wait for the time in Retry-After, then send the message again.

## stage-not-forward

- Code: `stage_not_forward`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#stage-not-forward`
- Status: 409
- Title: A stage only moves forward
- Next action: Move the channel to a stage after its current stage.

## telemetry-off

- Code: `telemetry_off`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#telemetry-off`
- Status: 409
- Title: Telemetry is off
- Next action: Set PARLEY_TELEMETRY to the URL of your collector on every node and restart them.

## too-many-devices

- Code: `too_many_devices`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#too-many-devices`
- Status: 400
- Title: The user has the most devices it may have
- Next action: Remove a device that the user no longer uses, then register the new one.

## too-many-members

- Code: `too_many_members`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#too-many-members`
- Status: 400
- Title: The channel has the most members its type allows
- Next action: Remove a member, or raise max_members on the channel type.

## too-many-secrets

- Code: `too_many_secrets`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#too-many-secrets`
- Status: 409
- Title: The app has two active secrets
- Next action: Revoke the older secret, then add a new one.

## too-many-webhooks

- Code: `too_many_webhooks`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#too-many-webhooks`
- Status: 409
- Title: The app has the most webhooks it may have
- Next action: Delete a webhook you no longer use, or send more event types to one webhook.

## unauthenticated

- Code: `unauthenticated`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#unauthenticated`
- Status: 401
- Title: Authentication failed
- Next action: Send a valid token in the Authorization header and the app API key in Parley-Api-Key.

## unavailable

- Code: `unavailable`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#unavailable`
- Status: 503
- Title: The service is not ready
- Next action: Wait and send the request again. Run parley doctor to see which check fails.

## upload-not-ready

- Code: `upload_not_ready`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#upload-not-ready`
- Status: 409
- Title: The upload is not ready
- Next action: Wait until the scrub of the upload is done, then attach it again.

## user-banned

- Code: `user_banned`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#user-banned`
- Status: 403
- Title: The user is banned
- Next action: Wait until the ban ends, or ask a moderator to lift it (DELETE /v1/bans).

## user-deactivated

- Code: `user_deactivated`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#user-deactivated`
- Status: 403
- Title: The user is deactivated
- Next action: Reactivate the user with a server token.

## validation-failed

- Code: `validation_failed`
- Type: `https://github.com/alternayte/parley/blob/main/docs/problems.md#validation-failed`
- Status: 400
- Title: The request is not valid
- Next action: Fix the fields named in errors and send the request again.
