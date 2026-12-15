package records

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
)

// Kind is the kind of a record_log row (Appendix E).
type Kind string

// The record log kinds.
const (
	ChannelOpened     Kind = "channel_opened"
	MemberJoined      Kind = "member_joined"
	MemberLeft        Kind = "member_left"
	PartyAssigned     Kind = "party_assigned"
	MessagePosted     Kind = "message_posted"
	MessageRevised    Kind = "message_revised"
	MessageRetracted  Kind = "message_retracted"
	ReactionAdded     Kind = "reaction_added"
	ReactionRemoved   Kind = "reaction_removed"
	StageChanged      Kind = "stage_changed"
	MemberSigned      Kind = "member_signed"
	PolicyUpgraded    Kind = "policy_upgraded"
	LegalHoldSet      Kind = "legal_hold_set"
	LegalHoldReleased Kind = "legal_hold_released"
)

// Row is a record_log row to append. Content is encrypted with the key of KeyOwner (the actor when empty).
type Row struct {
	Kind      Kind
	Subject   string
	Target    string
	MessageID *uuid.UUID
	Revision  int
	Audience  []string
	Data      map[string]any
	Content   any
	KeyOwner  string
}

// LogRow is a stored record_log row, as the chain check and the export read it.
type LogRow struct {
	AppID      uuid.UUID       `json:"app_id"`
	CID        string          `json:"cid"`
	RSeq       int64           `json:"rseq"`
	Kind       Kind            `json:"kind"`
	Subject    string          `json:"subject_id"`
	Target     *string         `json:"target_subject_id"`
	MessageID  *uuid.UUID      `json:"message_id"`
	Revision   *int            `json:"revision"`
	Ciphertext []byte          `json:"ciphertext"`
	Nonce      []byte          `json:"nonce"`
	Audience   []string        `json:"audience"`
	Data       json.RawMessage `json:"data" parley:"opaque"`
	CreatedAt  time.Time       `json:"created_at"`
	PrevHash   []byte          `json:"prev_hash"`
	Hash       []byte          `json:"hash"`
}

// Content is the encrypted part of a message row (Appendix E): the text, the attachment display names and custom.
type Content struct {
	Text   string          `json:"text"`
	Names  []string        `json:"names,omitempty"`
	Custom json.RawMessage `json:"custom,omitempty"`
}

func contentAAD(appID uuid.UUID, cid string, kind Kind, messageID *uuid.UUID, revision int, rseq int64) []byte {
	if messageID != nil {
		return []byte("parley:record:" + appID.String() + ":" + cid + ":" + messageID.String() + ":" + strconv.Itoa(revision))
	}
	return []byte("parley:record:" + appID.String() + ":" + cid + ":" + string(kind) + ":" + strconv.FormatInt(rseq, 10))
}

// Append adds one row to the record log of a channel in the transaction of ctx (§10.1). An advisory lock per
// channel orders the appends, so the chain has no forks.
func Append(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid string, r Row) (int64, error) {
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('parley:record:' || $1::text || ':' || $2, 0))`,
		appID, cid); err != nil {
		return 0, fmt.Errorf("lock record log: %w", err)
	}
	var rseq int64
	prev := make([]byte, sha256.Size)
	err := tx.QueryRow(ctx, `SELECT rseq, hash FROM record_log WHERE app_id = $1 AND cid = $2 ORDER BY rseq DESC LIMIT 1`,
		appID, cid).Scan(&rseq, &prev)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("read record head: %w", err)
	}
	row := LogRow{AppID: appID, CID: cid, RSeq: rseq + 1, Kind: r.Kind, Subject: r.Subject, MessageID: r.MessageID,
		Audience: r.Audience, CreatedAt: time.Now().UTC().Truncate(time.Microsecond), PrevHash: prev}
	if r.Target != "" {
		t := r.Target
		row.Target = &t
	}
	if r.Revision > 0 {
		v := r.Revision
		row.Revision = &v
	}
	data := r.Data
	if data == nil {
		data = map[string]any{}
	}
	if row.Data, err = Canonical(data); err != nil {
		return 0, fmt.Errorf("encode record data: %w", err)
	}
	if r.Content != nil {
		owner := r.KeyOwner
		if owner == "" {
			owner = r.Subject
		}
		key, err := ContentKey(ctx, keys, appID, cid, owner)
		if err != nil {
			return 0, err
		}
		plain, err := json.Marshal(r.Content)
		if err != nil {
			return 0, fmt.Errorf("encode record content: %w", err)
		}
		if row.Ciphertext, row.Nonce, err = apps.Seal(key, plain, contentAAD(appID, cid, r.Kind, r.MessageID, r.Revision, row.RSeq)); err != nil {
			return 0, err
		}
	}
	if row.Hash, err = Hash(row); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO record_log (app_id, cid, rseq, kind, subject_id, target_subject_id, message_id, revision,
		ciphertext, nonce, audience, data, created_at, prev_hash, hash) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		appID, cid, row.RSeq, string(row.Kind), row.Subject, row.Target, row.MessageID, row.Revision, row.Ciphertext, row.Nonce,
		row.Audience, []byte(row.Data), row.CreatedAt, row.PrevHash, row.Hash); err != nil {
		return 0, fmt.Errorf("append record row: %w", err)
	}
	return row.RSeq, nil
}

// Hash is SHA-256 over prev_hash and the RFC 8785 canonical JSON of the row's other columns (§10.1).
func Hash(r LogRow) ([]byte, error) {
	b64 := func(b []byte) any {
		if b == nil {
			return nil
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	var data any
	if err := json.Unmarshal(r.Data, &data); err != nil {
		return nil, fmt.Errorf("record data is not JSON: %w", err)
	}
	fields := map[string]any{
		"app_id": r.AppID.String(), "cid": r.CID, "kind": string(r.Kind), "rseq": r.RSeq, "subject_id": r.Subject,
		"target_subject_id": nil, "message_id": nil, "revision": nil, "ciphertext": b64(r.Ciphertext), "nonce": b64(r.Nonce),
		"audience": nil, "data": data, "created_at": r.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000Z"),
	}
	if r.Target != nil {
		fields["target_subject_id"] = *r.Target
	}
	if r.MessageID != nil {
		fields["message_id"] = r.MessageID.String()
	}
	if r.Revision != nil {
		fields["revision"] = *r.Revision
	}
	if r.Audience != nil {
		list := make([]any, len(r.Audience))
		for i, a := range r.Audience {
			list[i] = a
		}
		fields["audience"] = list
	}
	enc, err := Canonical(fields)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write(r.PrevHash)
	h.Write(enc)
	return h.Sum(nil), nil
}

const logColumns = `app_id, cid, rseq, kind, subject_id, target_subject_id, message_id, revision, ciphertext, nonce, audience, data,
	created_at, prev_hash, hash`

func scanLog(rows drel.Rows) (LogRow, error) {
	var r LogRow
	var kind string
	var data []byte
	err := rows.Scan(&r.AppID, &r.CID, &r.RSeq, &kind, &r.Subject, &r.Target, &r.MessageID, &r.Revision, &r.Ciphertext, &r.Nonce,
		&r.Audience, &data, &r.CreatedAt, &r.PrevHash, &r.Hash)
	r.Kind, r.Data = Kind(kind), data
	r.CreatedAt = r.CreatedAt.UTC()
	return r, err
}

// Log returns the record log of a channel in rseq order.
func Log(ctx context.Context, appID uuid.UUID, cid string) ([]LogRow, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT `+logColumns+` FROM record_log WHERE app_id = $1 AND cid = $2 ORDER BY rseq`,
		appID, cid)
	if err != nil {
		return nil, fmt.Errorf("read record log: %w", err)
	}
	defer rows.Close()
	var out []LogRow
	for rows.Next() {
		r, err := scanLog(rows)
		if err != nil {
			return nil, fmt.Errorf("read record log: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Want names one message revision to decrypt and the subject whose key encrypted it (the author).
type Want struct {
	MessageID uuid.UUID
	Revision  int
	Author    string
}

// Contents decrypts message revisions of one record channel. A revision whose author is erased is missing.
func Contents(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid string, want []Want) (map[Want]*Content, error) {
	out := map[Want]*Content{}
	if len(want) == 0 {
		return out, nil
	}
	msgIDs := make([]uuid.UUID, 0, len(want))
	var authors []string
	for _, w := range want {
		msgIDs = append(msgIDs, w.MessageID)
		authors = append(authors, w.Author)
	}
	ks, err := contentKeys(ctx, keys, appID, cid, authors)
	if err != nil {
		return nil, err
	}
	type stored struct {
		ct, nonce []byte
	}
	byRev := map[[2]any]stored{}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT message_id, revision, ciphertext, nonce FROM record_log
		WHERE app_id = $1 AND cid = $2 AND message_id = ANY($3) AND kind IN ('message_posted', 'message_revised')`, appID, cid, msgIDs)
	if err != nil {
		return nil, fmt.Errorf("read record content: %w", err)
	}
	for rows.Next() {
		var id uuid.UUID
		var rev int
		var s stored
		if err := rows.Scan(&id, &rev, &s.ct, &s.nonce); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read record content: %w", err)
		}
		byRev[[2]any{id, rev}] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read record content: %w", err)
	}
	for _, w := range want {
		key := ks[w.Author]
		s, ok := byRev[[2]any{w.MessageID, w.Revision}]
		if key == nil || !ok {
			continue
		}
		id := w.MessageID
		plain, err := apps.Open(key, s.ct, s.nonce, contentAAD(appID, cid, "", &id, w.Revision, 0))
		if err != nil {
			return nil, fmt.Errorf("decrypt record content of message %s: %w", w.MessageID, err)
		}
		var c Content
		if err := json.Unmarshal(plain, &c); err != nil {
			return nil, fmt.Errorf("decode record content: %w", err)
		}
		out[w] = &c
	}
	return out, nil
}

// Revisions returns the number of stored revisions of a record message.
func Revisions(ctx context.Context, appID uuid.UUID, cid string, messageID uuid.UUID) (int, error) {
	var n int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT coalesce(max(revision), 0) FROM record_log WHERE app_id = $1 AND cid = $2
		AND message_id = $3 AND kind IN ('message_posted', 'message_revised')`, appID, cid, messageID).Scan(&n)
	return n, err
}

// IsRecordChannel reports whether a channel has a record log.
func IsRecordChannel(ctx context.Context, appID uuid.UUID, cid string) (bool, error) {
	var ok bool
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM record_log WHERE app_id = $1 AND cid = $2)`,
		appID, cid).Scan(&ok)
	return ok, err
}

// Canonical encodes a JSON value as RFC 8785 canonical JSON: sorted keys, no spaces, minimal string escapes.
// Numbers must be integers.
func Canonical(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := canonical(&buf, val); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// PurgeDeletedApp deletes the record_log rows and anchors of a deleted app that are older than before, in the app
// transaction of ctx. Their content keys are destroyed already (§16 app delete); only the owner role may run it,
// through `parley audit purge` (SI-10, SI-16).
func PurgeDeletedApp(ctx context.Context, before time.Time) (int64, error) {
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM record_anchors WHERE signed_at < $1`, before); err != nil {
		return 0, fmt.Errorf("purge record anchors: %w", err)
	}
	n, err := tx.Exec(ctx, `DELETE FROM record_log WHERE created_at < $1`, before)
	if err != nil {
		return 0, fmt.Errorf("purge record log: %w", err)
	}
	return n, nil
}
