// Package export makes transcript exports of channels (§10.5): NDJSON and a self-contained HTML file, with a
// SHA256SUMS file over every file, in one ZIP. A full export of a record channel can carry the raw record log and
// its anchors, so that `parley record verify --export` proves the log offline.
package export

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/render"
)

// LinkTTL is how long a download link works (§10.5).
const LinkTTL = time.Hour

// Export states.
const (
	StatusPending = "pending"
	StatusDone    = "done"
	StatusFailed  = "failed"
)

// Errors of exports.
var (
	ErrNotFound = errors.New("export not found")
	ErrBadLink  = errors.New("the download link is not valid or has expired")
)

// Export kinds.
const (
	KindChannel = "channel"
	KindUser    = "user"
)

// Request is one export.
type Request struct {
	AppID         uuid.UUID
	ID            uuid.UUID
	Kind          string
	CID           string
	Full          bool
	Viewer        string // the member, by user ID, or by subject ID in a record channel; the user of a user export
	IncludeRecord bool
	Status        string
	ObjectKey     string
	Error         string
	CreatedAt     time.Time
	DoneAt        *time.Time
}

// Create records an export request and its audit row (SI-11). With full, viewer is empty.
func Create(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *channels.Channel, full bool, viewer ids.UserID,
	includeRecord bool, actor string) (*Request, error) {
	r := &Request{AppID: appID, ID: uuid.New(), Kind: KindChannel, CID: ch.ID().CID, Full: full, IncludeRecord: includeRecord && full && ch.Record,
		Status: StatusPending}
	view := "full"
	if !full {
		view = "member"
		var err error
		if r.Viewer, err = records.Ref(ctx, keys, appID, r.CID, ch.Record, viewer); err != nil {
			return nil, err
		}
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO exports (app_id, id, cid, view, viewer, include_record, status, requested_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, appID, r.ID, r.CID, view, r.Viewer, r.IncludeRecord, r.Status, actor); err != nil {
		return nil, fmt.Errorf("create export: %w", err)
	}
	if err := audit.App(ctx, appID, actor, "channel.exported", r.CID, map[string]any{"export_id": r.ID.String(), "view": view,
		"user_id": r.Viewer, "include_record": r.IncludeRecord}); err != nil {
		return nil, err
	}
	return r, nil
}

// Get returns an export.
func Get(ctx context.Context, appID, id uuid.UUID) (*Request, error) {
	r := &Request{AppID: appID, ID: id}
	var view string
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT kind, cid, view, viewer, include_record, status, object_key, error, created_at, done_at
		FROM exports WHERE app_id = $1 AND id = $2`, appID, id).
		Scan(&r.Kind, &r.CID, &view, &r.Viewer, &r.IncludeRecord, &r.Status, &r.ObjectKey, &r.Error, &r.CreatedAt, &r.DoneAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	r.Full = view == "full"
	return r, err
}

// View names what the export shows: full, member or user.
func (r *Request) View() string {
	switch {
	case r.Kind == KindUser:
		return "user"
	case r.Full:
		return "full"
	}
	return "member"
}

// CreateUser records a user export request and its audit row (§16).
func CreateUser(ctx context.Context, appID uuid.UUID, user ids.UserID, actor string) (*Request, error) {
	r := &Request{AppID: appID, ID: uuid.New(), Kind: KindUser, Viewer: string(user), Status: StatusPending}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO exports (app_id, id, kind, view, viewer, status, requested_by)
		VALUES ($1, $2, 'user', 'user', $3, $4, $5)`, appID, r.ID, r.Viewer, r.Status, actor); err != nil {
		return nil, fmt.Errorf("create export: %w", err)
	}
	if err := audit.App(ctx, appID, actor, "user.exported", "user:"+string(user), map[string]any{"export_id": r.ID.String()}); err != nil {
		return nil, err
	}
	return r, nil
}

// DeleteForUser deletes the user exports of a user and returns their object keys (erasure, §16).
func DeleteForUser(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `DELETE FROM exports WHERE app_id = $1 AND kind = 'user' AND viewer = $2
		RETURNING object_key`, appID, string(user))
	if err != nil {
		return nil, fmt.Errorf("delete user exports: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		if k != "" {
			out = append(out, k)
		}
	}
	return out, rows.Err()
}

// Pending lists the exports of an app that wait for a run, oldest first.
func Pending(ctx context.Context, appID uuid.UUID, olderThan time.Duration) ([]uuid.UUID, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id FROM exports WHERE app_id = $1 AND status = 'pending'
		AND created_at < now() - make_interval(secs => $2) ORDER BY created_at`, appID, olderThan.Seconds())
	if err != nil {
		return nil, fmt.Errorf("list exports: %w", err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Expired lists the object keys of exports whose link expired, and deletes their rows.
func Expired(ctx context.Context, appID uuid.UUID) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `DELETE FROM exports WHERE app_id = $1 AND created_at < now() - $2::interval
		RETURNING object_key`, appID, (2 * LinkTTL).String())
	if err != nil {
		return nil, fmt.Errorf("expire exports: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		if k != "" {
			out = append(out, k)
		}
	}
	return out, rows.Err()
}

// ObjectKey is where the ZIP of an export lives in the object store.
func ObjectKey(appID, id uuid.UUID) string {
	return "exports/" + appID.String() + "/" + id.String() + ".zip"
}

// Finish marks an export done (with its object) or failed.
func Finish(ctx context.Context, appID, id uuid.UUID, objectKey string, failure error) error {
	status, msg := StatusDone, ""
	if failure != nil {
		status, msg, objectKey = StatusFailed, failure.Error(), ""
	}
	_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE exports SET status = $3, object_key = $4, error = $5, done_at = now()
		WHERE app_id = $1 AND id = $2 AND status = 'pending'`, appID, id, status, objectKey, msg)
	return err
}

// Link returns the signed download path of an export, valid until expires.
func Link(ctx context.Context, keys *apps.Keyring, appID, id uuid.UUID, expires time.Time) (string, error) {
	sig, err := sign(ctx, keys, appID, id, expires.Unix())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("/v1/exports/%s/%s/download?expires=%d&sig=%s", appID, id, expires.Unix(), sig), nil
}

// CheckLink checks the signature and the expiry of a download link.
func CheckLink(ctx context.Context, keys *apps.Keyring, appID, id uuid.UUID, expires int64, sig string, now time.Time) error {
	want, err := sign(ctx, keys, appID, id, expires)
	if err != nil {
		return err
	}
	if !hmac.Equal([]byte(want), []byte(sig)) || now.Unix() > expires {
		return ErrBadLink
	}
	return nil
}

func sign(ctx context.Context, keys *apps.Keyring, appID, id uuid.UUID, expires int64) (string, error) {
	key, err := keys.Derive(ctx, appID, "export_link")
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id.String() + "|" + strconv.FormatInt(expires, 10)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// line is one NDJSON line of a transcript.
type line struct {
	Type      string           `json:"type" enum:"channel,message,seq.skip"`
	Channel   *render.Channel  `json:"channel,omitempty"`
	Message   *render.Message  `json:"message,omitempty"`
	Seq       int64            `json:"seq,omitempty"`
	Revisions []revisionLine   `json:"revisions,omitempty"`
	Replies   []render.Message `json:"replies,omitempty"`
}

type revisionLine struct {
	Revision int             `json:"revision"`
	Text     string          `json:"text"`
	Custom   json.RawMessage `json:"custom"`
}

// Build renders an export in the transaction of ctx and returns the ZIP. profile is the profile line of a user
// export, which the privacy package reads.
func Build(ctx context.Context, keys *apps.Keyring, r *Request, profile []byte) ([]byte, error) {
	if r.Kind == KindUser {
		return buildUser(ctx, keys, r, profile)
	}
	ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
	if err != nil {
		return nil, err
	}
	v := render.Viewer{Server: true}
	if !r.Full {
		user, err := render.RefUser(ctx, r.AppID, ch, r.Viewer)
		if err != nil {
			return nil, err
		}
		if user == "" {
			return nil, errors.New("the member of the export is erased")
		}
		v = render.Viewer{UserID: user}
	}
	visible, err := render.Filter(ctx, keys, r.AppID, ch, v)
	if err != nil {
		return nil, err
	}
	var lines []line
	var page []*messages.Message
	var items []messages.Item
	// History pages run newest first; the transcript runs oldest first.
	for before := ch.LastSeq + 1; before > 1; before -= messages.MaxHistoryLimit {
		got, err := messages.History(ctx, r.AppID, ch, messages.Page{Before: before, Limit: messages.MaxHistoryLimit}, visible)
		if err != nil {
			return nil, err
		}
		items = append(items, got...)
	}
	slices.Reverse(items)
	for _, it := range items {
		if it.Message != nil {
			page = append(page, it.Message)
		}
	}
	replies := map[uuid.UUID][]*messages.Message{}
	for _, m := range page {
		if m.ReplyCount == 0 {
			continue
		}
		list, err := messages.Replies(ctx, r.AppID, m, 0, messages.MaxHistoryLimit)
		if err != nil {
			return nil, err
		}
		for _, rp := range list {
			if visible == nil || visible(rp) {
				replies[m.ID()] = append(replies[m.ID()], rp)
			}
		}
	}
	all := slices.Clone(page)
	people := render.People(page...)
	for _, list := range replies {
		all = append(all, list...)
		people = append(people, render.People(list...)...)
	}
	people = append(people, ids.UserID(ch.CreatedBy))
	set, err := render.Load(ctx, keys, r.AppID, ch, people)
	if err != nil {
		return nil, err
	}
	if err := set.LoadMessages(ctx, all, v.UserID); err != nil {
		return nil, err
	}
	c := set.Channel(v, ch)
	lines = append(lines, line{Type: "channel", Channel: &c})
	def, err := ch.Policy()
	if err != nil {
		return nil, err
	}
	withRevisions := r.Full && ch.Record && (def == nil || def.Metadata.EditHistory == "auditors")
	for _, it := range items {
		if it.Message == nil {
			lines = append(lines, line{Type: "seq.skip", Seq: it.Seq})
			continue
		}
		msg := set.Message(v, it.Message)
		l := line{Type: "message", Message: &msg}
		for _, rp := range replies[it.Message.ID()] {
			l.Replies = append(l.Replies, set.Message(v, rp))
		}
		if withRevisions {
			revs, err := messages.RecordRevisions(ctx, keys, r.AppID, it.Message)
			if err != nil {
				return nil, err
			}
			for _, rv := range revs {
				l.Revisions = append(l.Revisions, revisionLine{Revision: rv.Revision, Text: rv.Text, Custom: rv.Custom})
			}
		}
		lines = append(lines, l)
	}
	files := map[string][]byte{}
	var nd bytes.Buffer
	enc := json.NewEncoder(&nd)
	enc.SetEscapeHTML(false)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			return nil, fmt.Errorf("encode transcript: %w", err)
		}
	}
	files["transcript.ndjson"] = nd.Bytes()
	if files["transcript.html"], err = transcriptHTML(lines, r.Full); err != nil {
		return nil, err
	}
	if r.IncludeRecord {
		rows, err := records.Log(ctx, r.AppID, r.CID)
		if err != nil {
			return nil, err
		}
		anchors, err := records.Anchors(ctx, r.AppID, r.CID)
		if err != nil {
			return nil, err
		}
		if files["record_log.ndjson"], err = ndjson(rows); err != nil {
			return nil, err
		}
		if files["anchors.ndjson"], err = ndjson(anchors); err != nil {
			return nil, err
		}
	}
	return pack(files)
}

func ndjson[T any](list []T) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, v := range list {
		if err := enc.Encode(v); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// pack writes the files and SHA256SUMS over them into a ZIP.
func pack(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	var sums bytes.Buffer
	for _, n := range names {
		h := sha256.Sum256(files[n])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), n)
	}
	files["SHA256SUMS"] = sums.Bytes()
	names = append(names, "SHA256SUMS")
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(files[n]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
