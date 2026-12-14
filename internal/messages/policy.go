package messages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
)

// Errors of the policy rules of the send path. The name guard text is fixed by §9.9.
var (
	ErrNameGuard        error = productText("This text may identify a participant whose identity is hidden from others.")
	ErrNameGuardBlocked error = productText("This text may identify a participant whose identity is hidden from others. The policy of the channel does not allow it.")
	ErrAudience               = errors.New("the audience is not allowed")
	ErrQuoteAudience          = errors.New("a restricted message cannot be quoted in a message with another audience")
)

// policyView is the disclosure view of a policy channel for the send path, or nil for a channel without a policy.
func policyView(ctx context.Context, keys *apps.Keyring, ch *channels.Channel) (*disclosure.ChannelView, error) {
	if ch.PolicyVersionID == nil {
		return nil, nil
	}
	return channels.View(ctx, keys, ch)
}

// resolveMentions turns the mentions of a request into stored user IDs (§9.4). In a policy channel an input that
// names nobody that the sender may name is dropped, exactly like a non-member (SI-20).
func resolveMentions(v *disclosure.ChannelView, sender ids.UserID, server bool, in []ids.UserID) []string {
	out := make([]string, 0, len(in))
	for _, m := range in {
		u, ok := v.Subject(sender, server, string(m), disclosure.Alias)
		if ok && !slices.Contains(out, string(u)) {
			out = append(out, string(u))
		}
	}
	return out
}

// checkAudience validates the audience of a new message (§9.7) and returns the stored audience (nil = everyone).
// A reply always has its parent's audience.
func checkAudience(v *disclosure.ChannelView, sender ids.UserID, server bool, audience []string, parent, quoted *Message) ([]string, error) {
	if parent != nil {
		if len(audience) > 0 && !sameParties(audience, parent.Audience) {
			return nil, fmt.Errorf("%w: a reply has the audience of its parent", ErrInvalid)
		}
		audience = parent.Audience
	} else if len(audience) > 0 {
		if v == nil || v.Policy == nil {
			return nil, fmt.Errorf("%w: only messages in a policy channel can have an audience", ErrInvalid)
		}
		for _, p := range audience {
			if !v.Policy.HasParty(p) {
				return nil, fmt.Errorf("%w: the audience names an unknown party", ErrInvalid)
			}
		}
		if !server && !v.Policy.CanUseAudience(v.Party(sender), audience) {
			return nil, fmt.Errorf("%w: your party may not post to this audience", ErrAudience)
		}
	}
	if len(audience) == 0 {
		audience = nil
	}
	if quoted != nil && quoted.Audience != nil && !sameParties(quoted.Audience, audience) {
		return nil, ErrQuoteAudience
	}
	return audience, nil
}

func sameParties(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// checkNameGuard runs the name guard of a policy channel on a send or an edit (§9.9).
func checkNameGuard(ctx context.Context, appID uuid.UUID, v *disclosure.ChannelView, sender ids.UserID, confirmed bool, texts ...string) error {
	if v == nil || v.Policy == nil || sender == "" || v.Policy.NameGuard == "off" {
		return nil
	}
	list := make([]ids.UserID, 0, len(v.Members))
	for u, m := range v.Members {
		if m.Active {
			list = append(list, u)
		}
	}
	profiles, err := channels.Profiles(ctx, appID, list)
	if err != nil {
		return err
	}
	switch v.NameGuard(sender, profiles, texts...) {
	case disclosure.GuardBlock:
		return ErrNameGuardBlocked
	case disclosure.GuardWarn:
		if !confirmed {
			return ErrNameGuard
		}
	}
	return nil
}

// canSee reports whether a sender may see a message for a reply or a quote: the audience rule of §9.7.
func canSee(v *disclosure.ChannelView, sender ids.UserID, server bool, m *Message) bool {
	return server || InAudience(v, sender, m)
}

// InAudience reports whether a viewer is in the audience of a message: everyone for an open message; for a
// restricted one the sender and the members of the audience parties (§9.7).
func InAudience(v *disclosure.ChannelView, viewer ids.UserID, m *Message) bool {
	if m.Audience == nil {
		return true
	}
	if m.UserID != nil && *m.UserID == string(viewer) {
		return true
	}
	if v == nil {
		return false
	}
	mem, ok := v.Members[viewer]
	return ok && slices.Contains(m.Audience, mem.Party)
}

// attachmentNames returns the display names of the uploads in stored attachments, for the name guard.
func attachmentNames(ctx context.Context, appID uuid.UUID, raw []byte) []string {
	var list []StoredAttachment
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	var out []string
	for _, a := range list {
		if id, err := uuid.Parse(a.UploadID); err == nil {
			if u, err := files.Get(ctx, appID, id); err == nil {
				out = append(out, u.DisplayName, u.OriginalName)
			}
		}
	}
	return out
}

// UploadVisible reports whether a viewer may download an upload: every restricted message that carries the upload
// must have the viewer in its audience (§9.7). The uploader always may.
func UploadVisible(ctx context.Context, appID uuid.UUID, v *disclosure.ChannelView, viewer ids.UserID, cid string, uploadID uuid.UUID) (bool, error) {
	ref, err := json.Marshal([]StoredAttachment{{UploadID: uploadID.String()}})
	if err != nil {
		return false, err
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.CID.Eq(cid), drel.Raw("attachments @> ?::jsonb AND audience IS NOT NULL", string(ref)))).All(ctx)
	if err != nil {
		return false, fmt.Errorf("load messages of an upload: %w", err)
	}
	if err := hydrate(ctx, appID, list...); err != nil {
		return false, err
	}
	for _, m := range list {
		if !InAudience(v, viewer, m) {
			return false, nil
		}
	}
	return true, nil
}

// UploadPosition returns the 1-based position of an upload in the first message that carries it, or 1.
func UploadPosition(ctx context.Context, appID uuid.UUID, cid string, uploadID uuid.UUID) (int, error) {
	ref, err := json.Marshal([]StoredAttachment{{UploadID: uploadID.String()}})
	if err != nil {
		return 0, err
	}
	m, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.CID.Eq(cid), drel.Raw("attachments @> ?::jsonb", string(ref)))).
		OrderBy(Messages.Seq.Asc()).FirstOrNil(ctx)
	if err != nil {
		return 0, fmt.Errorf("load the message of an upload: %w", err)
	}
	if m != nil {
		for i, a := range m.StoredAttachments() {
			if a.UploadID == uploadID.String() {
				return i + 1, nil
			}
		}
	}
	return 1, nil
}

// productText is an error whose text users read as it is: a full sentence.
type productText string

func (e productText) Error() string { return string(e) }
