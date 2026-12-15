package app

import (
	"errors"
	"fmt"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/hooks"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/config"
	"github.com/alternayte/parley/internal/disclosure"
	files "github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/moderation"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/privacy"
	"github.com/alternayte/parley/internal/records/export"
	"github.com/alternayte/parley/internal/timeline"
	"github.com/alternayte/parley/internal/tokens"
	"github.com/alternayte/parley/internal/users"
)

// ProblemBase is the base of every problem type URI (REQ-AGT-007).
const ProblemBase = "https://github.com/alternayte/parley/blob/main/docs/problems.md#"

// Problem is an RFC 9457 problem details body with Parley's extensions.
type Problem struct {
	Type       string              `json:"type"`
	Title      string              `json:"title"`
	Status     int                 `json:"status"`
	Detail     string              `json:"detail,omitempty"`
	Code       string              `json:"code"`
	Field      string              `json:"field,omitempty"`
	NextAction string              `json:"next_action"`
	Errors     []*huma.ErrorDetail `json:"errors,omitempty"`
	RetryAfter int                 `json:"-"`
}

// Error returns the detail.
func (p *Problem) Error() string { return p.Detail }

// GetStatus returns the HTTP status.
func (p *Problem) GetStatus() int { return p.Status }

// GetHeaders adds Retry-After to a rate-limited answer.
func (p *Problem) GetHeaders() http.Header {
	h := http.Header{}
	if p.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(p.RetryAfter))
	}
	return h
}

// ContentType makes Huma send application/problem+json.
func (p *Problem) ContentType(string) string { return "application/problem+json" }

// Codes lists every problem code with its status, title and next action. docs/problems.md lists the same set.
var Codes = map[string]struct {
	Status     int
	Title      string
	NextAction string
}{
	"validation_failed":         {400, "The request is not valid", "Fix the fields named in errors and send the request again."},
	"unauthenticated":           {401, "Authentication failed", "Send a valid token in the Authorization header and the app API key in Parley-Api-Key."},
	"forbidden":                 {403, "The action is not allowed", "Use a token whose user or role has the grant for this action."},
	"not_found":                 {404, "The resource does not exist", "Check the ID in the path. Create the resource first if it does not exist."},
	"conflict":                  {409, "The request conflicts with the current state", "Read the resource again and send a request that fits its current state."},
	"method_not_allowed":        {405, "The method is not allowed", "Use a method that the route lists in the API reference."},
	"payload_too_large":         {413, "The request body is too large", "Send a smaller body."},
	"licence_invalid":           {400, "The licence key does not verify", "Send the key exactly as the licence issuer sent it, or ask the issuer for a new key."},
	"telemetry_off":             {409, "Telemetry is off", "Set PARLEY_TELEMETRY to the URL of your collector on every node and restart them."},
	"idempotency_reuse":         {422, "The idempotency key was used with another body", "Use a new Idempotency-Key for a new request."},
	"rate_limited":              {429, "Too many requests", "Wait for the time in Retry-After, then send the request again."},
	"internal":                  {500, "The server failed", "Send the request again. If it fails again, give the request ID to the operator."},
	"unavailable":               {503, "The service is not ready", "Wait and send the request again. Run parley doctor to see which check fails."},
	"channel_frozen":            {403, "The channel is frozen", "Unfreeze the channel with a server token or a user who has the freeze_channel grant."},
	"record_channel":            {409, "A record channel keeps every event", "Delete the message without hard; to remove content, erase the user. Use a standard channel type for content that may be removed."},
	"not_record_channel":        {400, "The channel is not a record channel", "Use a channel of a channel type with record set to true."},
	"legal_hold":                {409, "A legal hold applies", "Release the legal hold first, with a server token or an app admin."},
	"export_link_invalid":       {403, "The download link is not valid", "Read the export again with getExport for a new link. A link works for 1 hour after the export is done."},
	"invalid_delete_mode":       {400, "The delete mode is not known", "Send mode hard or anonymize, or leave it out to use the app setting on_user_delete."},
	"too_many_members":          {400, "The channel has the most members its type allows", "Remove a member, or raise max_members on the channel type."},
	"distinct_refused":          {400, "The channel type does not allow distinct channels", "Create the channel with an ID, or use a type that allows distinct channels."},
	"message_too_long":          {400, "The message text is too long", "Shorten the text, or raise max_message_length on the channel type."},
	"not_member":                {404, "The channel does not exist or the user is not a member", "Add the user to the channel with a server token."},
	"too_many_secrets":          {409, "The app has two active secrets", "Revoke the older secret, then add a new one."},
	"last_secret":               {409, "The app needs one active secret", "Add a new secret first, then revoke this one."},
	"channel_type_exists":       {409, "A channel type with this name exists", "Use another name, or update the existing type."},
	"channel_type_in_use":       {409, "The channel type has channels", "Delete the channels of this type first."},
	"not_contact":               {403, "A member is not a contact of the creator", "Add the user to the creator's contacts with PUT /v1/users/{user_id}/contacts, or create the channel with a server token."},
	"user_deactivated":          {403, "The user is deactivated", "Reactivate the user with a server token."},
	"file_type_refused":         {415, "The channel type does not allow this file type", "Upload a file of an allowed type, or add the type to allowed_mime_types of the channel type."},
	"upload_not_ready":          {409, "The upload is not ready", "Wait until the scrub of the upload is done, then attach it again."},
	"party_required":            {400, "A member of a policy channel needs a party", "Give each member a party of the channel's policy, or set default_party in the policy."},
	"disclosure_would_decrease": {409, "The change would show someone at a lower level", "Keep every level the same or higher at the current and later stages; errors lists each item that goes down."},
	"stage_not_forward":         {409, "A stage only moves forward", "Move the channel to a stage after its current stage."},
	"policy_template_exists":    {409, "A policy template with this name exists", "Use another name, or add a version to the existing template."},
	"cannot_sign":               {403, "The party of the member may not sign", "Add the party to signing in a new policy version, then upgrade the channel."},
	"no_policy":                 {400, "The channel has no disclosure policy", "Use a channel of a type with a policy template."},
	"name_guard":                {409, "The text may identify a hidden participant", "Remove the name from the text, or send it again with confirm_name_guard set to true."},
	"name_guard_blocked":        {409, "The text may identify a hidden participant", "Remove the name from the text and send it again."},
	"quote_audience":            {409, "A restricted message cannot be quoted here", "Quote the message only in a message with the same audience."},
	"scrub_refused":             {415, "The file cannot be cleaned of its metadata", "Remove the parts that the detail names, or upload another file type."},
	"hook_rejected":             {422, "The before-send hook refused the message", "Change the message as the detail says, or ask the app owner why the hook refuses it."},
	"too_many_devices":          {400, "The user has the most devices it may have", "Remove a device that the user no longer uses, then register the new one."},
	"too_many_webhooks":         {409, "The app has the most webhooks it may have", "Delete a webhook you no longer use, or send more event types to one webhook."},
	"authorization_pending":     {400, "The login waits for approval", "Approve the code in the dashboard page that parley login printed, then poll again after the interval."},
	"slow_down":                 {400, "The CLI polls too fast", "Wait 5 seconds more between polls."},
	"expired_token":             {400, "The login request expired or was used", "Run parley login again for a new code."},
	"access_denied":             {403, "The login request was denied", "Run parley login again and approve the new code in the dashboard."},
	"blocklist_blocked":         {400, "A blocklist refuses the text", "Remove the blocked words from the text and send it again."},
	"blocklist_in_use":          {409, "A channel type uses the blocklist", "Remove the blocklist from the blocklists of each channel type first."},
	"user_banned":               {403, "The user is banned", "Wait until the ban ends, or ask a moderator to lift it (DELETE /v1/bans)."},
	"slow_mode":                 {429, "The channel is in slow mode", "Wait for the time in Retry-After, then send the message again."},
	"resync_required":           {409, "The sync cursor is too old or too far behind", "Reload the channel list and the history, then sync with the cursor of the next connection.ok."},
}

// NewProblem builds a problem from a code.
func NewProblem(code, detail, field string) *Problem {
	c, ok := Codes[code]
	if !ok {
		c = Codes["internal"]
		code = "internal"
	}
	return &Problem{Type: ProblemBase + strings.ReplaceAll(code, "_", "-"), Title: c.Title, Status: c.Status,
		Detail: detail, Code: code, Field: field, NextAction: c.NextAction}
}

var humaErrorsOnce sync.Once

// installHumaErrors makes Huma's own errors (validation, 404 of a route) problems with codes. huma.NewError is a
// package variable: it is set once per process, whatever the number of servers.
func installHumaErrors() { humaErrorsOnce.Do(setHumaErrors) }

func setHumaErrors() {
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		code := "internal"
		switch status {
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			code = "validation_failed"
			status = http.StatusBadRequest
		case http.StatusUnauthorized:
			code = "unauthenticated"
		case http.StatusForbidden:
			code = "forbidden"
		case http.StatusNotFound:
			code = "not_found"
		case http.StatusMethodNotAllowed:
			code = "method_not_allowed"
		case http.StatusConflict:
			code = "conflict"
		case http.StatusRequestEntityTooLarge:
			code = "payload_too_large"
		case http.StatusTooManyRequests:
			code = "rate_limited"
		case http.StatusServiceUnavailable:
			code = "unavailable"
		}
		p := NewProblem(code, msg, "")
		p.Status = status
		for _, e := range errs {
			var d *huma.ErrorDetail
			if errors.As(e, &d) {
				p.Errors = append(p.Errors, d)
				if p.Field == "" {
					p.Field = strings.TrimPrefix(strings.TrimPrefix(d.Location, "body."), "query.")
				}
			} else if e != nil {
				p.Errors = append(p.Errors, &huma.ErrorDetail{Message: e.Error()})
			}
		}
		return p
	}
}

// toProblem maps a domain error to a problem. It is the one place where errors become API answers.
func toProblem(err error) error {
	if err == nil {
		return nil
	}
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	var se huma.StatusError
	if errors.As(err, &se) {
		return se
	}
	var ct *channeltypes.InvalidError
	var slow *messages.SlowModeError
	var inv *disclosure.InvalidError
	switch {
	case errors.As(err, &inv):
		code := "validation_failed"
		if errors.Is(err, channels.ErrStageNotForward) || inv.Summary != "invalid policy definition" && inv.Summary != "invalid policy template" {
			code = "disclosure_would_decrease"
		}
		pr := NewProblem(code, err.Error(), "")
		for _, p := range inv.Problems {
			pr.Errors = append(pr.Errors, &huma.ErrorDetail{Location: p.Field, Message: p.Message})
		}
		if len(inv.Problems) > 0 {
			pr.Field = inv.Problems[0].Field
		}
		return pr
	case errors.Is(err, messages.ErrNameGuardBlocked):
		return NewProblem("name_guard_blocked", err.Error(), "text")
	case errors.Is(err, messages.ErrNameGuard):
		return NewProblem("name_guard", err.Error(), "text")
	case errors.Is(err, messages.ErrQuoteAudience):
		return NewProblem("quote_audience", err.Error(), "quoted_message_id")
	case errors.Is(err, messages.ErrAudience):
		return NewProblem("forbidden", err.Error(), "audience")
	case errors.Is(err, channels.ErrPartyRequired):
		return NewProblem("party_required", err.Error(), "members")
	case errors.Is(err, channels.ErrUnknownParty), errors.Is(err, channels.ErrUnknownStage):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, channels.ErrStageNotForward):
		return NewProblem("stage_not_forward", err.Error(), "stage")
	case errors.Is(err, disclosure.ErrTemplateExists):
		return NewProblem("policy_template_exists", err.Error(), "name")
	case errors.Is(err, disclosure.ErrTemplateNotFound):
		return NewProblem("not_found", err.Error(), "")
	case errors.Is(err, channels.ErrCannotSign):
		return NewProblem("cannot_sign", err.Error(), "")
	case errors.Is(err, channels.ErrNoPolicy):
		return NewProblem("no_policy", err.Error(), "")
	case errors.As(err, &ct):
		pr := NewProblem("validation_failed", err.Error(), "config")
		for _, msg := range ct.Problems {
			pr.Errors = append(pr.Errors, &huma.ErrorDetail{Message: msg})
		}
		return pr
	case errors.Is(err, auth.ErrUnauthenticated):
		return NewProblem("unauthenticated", "authentication failed", "")
	case errors.Is(err, users.ErrDeactivated):
		return NewProblem("user_deactivated", err.Error(), "")
	case errors.Is(err, auth.ErrForbidden), errors.Is(err, messages.ErrForbidden):
		return NewProblem("forbidden", err.Error(), "")
	case errors.Is(err, messages.ErrRecordChannel):
		return NewProblem("record_channel", err.Error(), "")
	case errors.Is(err, channels.ErrHeld):
		return NewProblem("legal_hold", err.Error(), "")
	case errors.Is(err, export.ErrBadLink):
		return NewProblem("export_link_invalid", err.Error(), "sig")
	case errors.Is(err, export.ErrNotFound):
		return NewProblem("not_found", err.Error(), "export_id")
	case errors.Is(err, privacy.ErrInvalidMode):
		return NewProblem("invalid_delete_mode", err.Error(), "mode")
	case errors.Is(err, messages.ErrFrozen), errors.Is(err, channels.ErrFrozen):
		return NewProblem("channel_frozen", err.Error(), "")
	case errors.Is(err, messages.ErrTooLong):
		return NewProblem("message_too_long", err.Error(), "text")
	case errors.Is(err, channels.ErrTooManyMembers):
		return NewProblem("too_many_members", err.Error(), "members")
	case errors.Is(err, channels.ErrDistinctRefused):
		return NewProblem("distinct_refused", err.Error(), "id")
	case errors.Is(err, users.ErrNotContact):
		return NewProblem("not_contact", err.Error(), "members")
	case errors.Is(err, files.ErrTooLarge):
		return NewProblem("payload_too_large", err.Error(), "")
	case errors.Is(err, files.ErrTypeRefused):
		return NewProblem("file_type_refused", err.Error(), "")
	case errors.Is(err, files.ErrEmpty):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, files.ErrNotFound):
		return NewProblem("not_found", err.Error(), "upload_id")
	case errors.Is(err, messages.ErrNotAttachable):
		return NewProblem("upload_not_ready", err.Error(), "attachments")
	case errors.Is(err, timeline.ErrResyncRequired):
		return NewProblem("resync_required", err.Error(), "cursor")
	case errors.Is(err, channels.ErrNotMember):
		return NewProblem("not_member", err.Error(), "")
	case errors.Is(err, apps.ErrTooManySecrets):
		return NewProblem("too_many_secrets", err.Error(), "")
	case errors.Is(err, apps.ErrLastSecret):
		return NewProblem("last_secret", err.Error(), "")
	case errors.Is(err, channeltypes.ErrExists):
		return NewProblem("channel_type_exists", err.Error(), "name")
	case errors.Is(err, channeltypes.ErrInUse):
		return NewProblem("channel_type_in_use", err.Error(), "")
	case errors.Is(err, apps.ErrNotFound), errors.Is(err, users.ErrNotFound), errors.Is(err, channels.ErrNotFound),
		errors.Is(err, messages.ErrNotFound), errors.Is(err, channeltypes.ErrNotFound):
		return NewProblem("not_found", err.Error(), "")
	case errors.Is(err, channels.ErrUnknownUser):
		return NewProblem("validation_failed", err.Error(), "members")
	case errors.Is(err, apps.ErrUnknownSetting), errors.Is(err, apps.ErrInvalidSetting), errors.Is(err, apps.ErrInvalidName),
		errors.Is(err, users.ErrInvalid), errors.Is(err, users.ErrTooMany), errors.Is(err, channels.ErrInvalid),
		errors.Is(err, messages.ErrInvalid):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, moderation.ErrNotFound):
		return NewProblem("not_found", err.Error(), "flag_id")
	case errors.Is(err, moderation.ErrDecided):
		return NewProblem("conflict", err.Error(), "")
	case errors.Is(err, moderation.ErrInvalid):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, moderation.ErrUserNotInScope):
		return NewProblem("not_member", err.Error(), "user_id")
	case errors.Is(err, modrules.ErrBlocked):
		return NewProblem("blocklist_blocked", err.Error(), "text")
	case errors.Is(err, modrules.ErrBlocklistInUse):
		return NewProblem("blocklist_in_use", err.Error(), "")
	case errors.Is(err, modrules.ErrBlocklistNotFound), errors.Is(err, modrules.ErrBanNotFound):
		return NewProblem("not_found", err.Error(), "")
	case errors.Is(err, modrules.ErrBlocklistInvalid):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, modrules.ErrBanned):
		return NewProblem("user_banned", err.Error(), "")
	case errors.As(err, &slow):
		p := NewProblem("slow_mode", err.Error(), "")
		p.RetryAfter = slow.Seconds()
		return p
	case errors.Is(err, messages.ErrHookRejected):
		return NewProblem("hook_rejected", err.Error(), "")
	case errors.Is(err, config.ErrInvalid):
		return NewProblem("validation_failed", err.Error(), "config")
	case errors.Is(err, tokens.ErrPending):
		return NewProblem("authorization_pending", err.Error(), "device_code")
	case errors.Is(err, tokens.ErrSlowDown):
		return NewProblem("slow_down", err.Error(), "device_code")
	case errors.Is(err, tokens.ErrExpired):
		return NewProblem("expired_token", err.Error(), "device_code")
	case errors.Is(err, tokens.ErrDenied):
		return NewProblem("access_denied", err.Error(), "device_code")
	case errors.Is(err, tokens.ErrNotFound):
		return NewProblem("not_found", err.Error(), "token_id")
	case errors.Is(err, tokens.ErrInvalid):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, hooks.ErrNotFound):
		return NewProblem("not_found", err.Error(), "")
	case errors.Is(err, hooks.ErrInvalid):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, delivery.ErrTooMany):
		return NewProblem("too_many_webhooks", err.Error(), "")
	case errors.Is(err, delivery.ErrNotFound), errors.Is(err, delivery.ErrDeliveryNotFound):
		return NewProblem("not_found", err.Error(), "")
	case errors.Is(err, delivery.ErrInvalidWebhook):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, delivery.ErrEmailNotSet):
		return NewProblem("not_found", err.Error(), "")
	case errors.Is(err, delivery.ErrInvalidEmail):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, delivery.ErrBadUnsubscribe):
		return NewProblem("validation_failed", err.Error(), "token")
	case errors.Is(err, delivery.ErrProviderNotFound):
		return NewProblem("not_found", err.Error(), "provider_id")
	case errors.Is(err, delivery.ErrInvalidProvider):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, delivery.ErrProviderExists):
		return NewProblem("conflict", err.Error(), "name")
	case errors.Is(err, users.ErrTooManyDevices):
		return NewProblem("too_many_devices", err.Error(), "")
	case errors.Is(err, users.ErrDeviceNotFound):
		return NewProblem("not_found", err.Error(), "device_id")
	case errors.Is(err, notifications.ErrNotFound):
		return NewProblem("not_found", err.Error(), "notification_id")
	case errors.Is(err, notifications.ErrInvalid):
		return NewProblem("validation_failed", err.Error(), "")
	case errors.Is(err, messages.ErrDuplicateKey):
		return NewProblem("conflict", err.Error(), "client_msg_id")
	}
	return NewProblem("internal", "the server failed", "")
}

func problemf(code, field, format string, a ...any) *Problem {
	return NewProblem(code, fmt.Sprintf(format, a...), field)
}
