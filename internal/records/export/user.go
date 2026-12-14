package export

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/render"
)

// userLine is one NDJSON line of a user export. Other people appear as the user saw them: the lines come from the
// renderer with the user as the viewer.
type userLine struct {
	Type       string             `json:"type" enum:"membership,message,reaction,upload"`
	Channel    *render.Channel    `json:"channel,omitempty"`
	Membership *render.Membership `json:"membership,omitempty"`
	Message    *render.Message    `json:"message,omitempty"`
	Reaction   *reactionLine      `json:"reaction,omitempty"`
	Upload     *uploadLine        `json:"upload,omitempty"`
}

type reactionLine struct {
	CID       string `json:"cid"`
	MessageID string `json:"message_id"`
	Type      string `json:"type"`
	Score     int    `json:"score"`
}

type uploadLine struct {
	ID        string `json:"id"`
	CID       string `json:"cid"`
	Name      string `json:"name"`
	MIME      string `json:"mime"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	CreatedAt string `json:"created_at"`
}

// buildUser writes the export of one user (§16): the profile, memberships, the user's messages, reactions and
// uploads metadata.
func buildUser(ctx context.Context, keys *apps.Keyring, r *Request, profile []byte) ([]byte, error) {
	user := ids.UserID(r.Viewer)
	cids, err := messages.AuthorChannels(ctx, r.AppID, user)
	if err != nil {
		return nil, err
	}
	member, err := channels.UserCIDs(ctx, r.AppID, user)
	if err != nil {
		return nil, err
	}
	subjects, err := records.SubjectsOfUser(ctx, r.AppID, user)
	if err != nil {
		return nil, err
	}
	for _, s := range subjects {
		cids = append(cids, s.CID)
	}
	cids = append(cids, member...)
	slices.Sort(cids)
	cids = slices.Compact(cids)
	var b bytes.Buffer
	b.Write(profile)
	b.WriteByte('\n')
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, cid := range cids {
		if err := userChannel(ctx, keys, r.AppID, user, cid, enc); err != nil {
			return nil, err
		}
	}
	return pack(map[string][]byte{"user.ndjson": b.Bytes()})
}

func userChannel(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID, cid string, enc *json.Encoder) error {
	ch, err := channels.Get(ctx, appID, ids.CID(cid))
	if err != nil {
		return err
	}
	author, err := records.Ref(ctx, keys, appID, cid, ch.Record, user)
	if err != nil {
		return err
	}
	list, err := messages.ByAuthor(ctx, appID, cid, author, ch.Record)
	if err != nil {
		return err
	}
	set, err := render.Load(ctx, keys, appID, ch, append(render.People(list...), user))
	if err != nil {
		return err
	}
	if err := set.LoadMessages(ctx, list, user); err != nil {
		return err
	}
	v := render.Viewer{UserID: user}
	c := set.Channel(v, ch)
	line := userLine{Type: "membership", Channel: &c}
	if m, err := channels.GetMember(ctx, appID, ids.CID(cid), user); err == nil {
		line.Membership = render.OwnMembership(m)
	}
	if err := enc.Encode(line); err != nil {
		return fmt.Errorf("encode user export: %w", err)
	}
	for _, m := range list {
		msg := set.Message(v, m)
		if err := enc.Encode(userLine{Type: "message", Message: &msg}); err != nil {
			return err
		}
	}
	reactions, err := messages.ReactionsBy(ctx, appID, cid, author)
	if err != nil {
		return err
	}
	for _, rc := range reactions {
		if err := enc.Encode(userLine{Type: "reaction", Reaction: &reactionLine{CID: cid, MessageID: rc.MessageID.String(),
			Type: rc.Type, Score: rc.Score}}); err != nil {
			return err
		}
	}
	ups, err := files.ByAuthor(ctx, appID, cid, author, ch.Record)
	if err != nil {
		return err
	}
	if err := files.OpenNames(ctx, keys, appID, toMap(ups)); err != nil {
		return err
	}
	for _, u := range ups {
		if err := enc.Encode(userLine{Type: "upload", Upload: &uploadLine{ID: u.ID().String(), CID: cid, Name: u.OriginalName,
			MIME: u.MIME, Size: u.Size, SHA256: u.SHA256, CreatedAt: u.CreatedAt().UTC().Format("2006-01-02T15:04:05Z")}}); err != nil {
			return err
		}
	}
	return nil
}

func toMap(list []*files.Upload) map[uuid.UUID]*files.Upload {
	out := map[uuid.UUID]*files.Upload{}
	for _, u := range list {
		out[u.ID()] = u
	}
	return out
}
