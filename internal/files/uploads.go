package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// Scrub states of an upload (§5 uploads).
const (
	ScrubPending    = "pending"
	ScrubDone       = "done"
	ScrubRefused    = "refused"
	ScrubNotNeeded  = "not_needed"
	maxDisplayRunes = 255
)

// Errors of uploads.
var (
	ErrNotFound    = errors.New("upload not found")
	ErrTooLarge    = errors.New("the file is larger than the channel type allows")
	ErrTypeRefused = errors.New("the channel type does not allow this file type")
	ErrEmpty       = errors.New("the file is empty")
)

// SaveInput is a new upload.
type SaveInput struct {
	AppID   uuid.UUID
	CID     ids.CID
	UserID  ids.UserID // empty for a server upload without a user
	Name    string     // the original file name
	Body    io.Reader
	MaxSize int64
	Allowed []string // MIME types or "type/*"; empty allows every type
	// Record is the uploader's subject and content key in a record channel: the row names the subject and the
	// names, the report and the object are encrypted (§10.1).
	Record *RecordKey
}

// Received is an upload body in a temporary file, with its size, SHA-256 and sniffed type. Close removes the file.
type Received struct {
	File   *os.File
	Size   int64
	SHA256 string
	MIME   string
}

// Receive reads the body of an upload to a temporary file and checks the size and type rules (§11.1).
func Receive(in SaveInput) (*Received, error) {
	f, err := os.CreateTemp("", "parley-upload-*")
	if err != nil {
		return nil, fmt.Errorf("receive upload: %w", err)
	}
	fail := func(err error) (*Received, error) {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(in.Body, in.MaxSize+1))
	if err != nil {
		return fail(fmt.Errorf("receive upload: %w", err))
	}
	if n > in.MaxSize {
		return fail(fmt.Errorf("%w: the limit is %d bytes", ErrTooLarge, in.MaxSize))
	}
	if n == 0 {
		return fail(ErrEmpty)
	}
	mime, err := Sniff(f, n)
	if err != nil {
		return fail(fmt.Errorf("receive upload: %w", err))
	}
	if !Allowed(in.Allowed, mime) {
		return fail(fmt.Errorf("%w: %s", ErrTypeRefused, mime))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail(fmt.Errorf("receive upload: %w", err))
	}
	return &Received{File: f, Size: n, SHA256: hex.EncodeToString(h.Sum(nil)), MIME: mime}, nil
}

// Close removes the temporary file.
func (r *Received) Close() {
	r.File.Close()
	os.Remove(r.File.Name())
}

// Allowed reports whether a type is in a list of types and "type/*" patterns. An empty list allows every type.
func Allowed(list []string, mime string) bool {
	if len(list) == 0 {
		return true
	}
	major, _, _ := strings.Cut(mime, "/")
	for _, a := range list {
		if a == mime || a == major+"/*" || a == "*/*" {
			return true
		}
	}
	return false
}

// CleanName keeps the base name of a file name, without control characters, at most 255 characters.
func CleanName(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if name == "." || name == "/" {
		name = ""
	}
	for utf8.RuneCountInString(name) > maxDisplayRunes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

// ObjectKey is where an upload lives in the object store (§11.1).
func ObjectKey(appID, id uuid.UUID) string { return "uploads/" + appID.String() + "/" + id.String() }

// Insert stores the row of an upload whose object is in the store. It runs in the app transaction of ctx.
func Insert(ctx context.Context, in SaveInput, id uuid.UUID, r *Received, scrub string) (*Upload, error) {
	name := CleanName(in.Name)
	original, display := name, name
	var user, subject *string
	if in.Record != nil {
		var err error
		if original, err = sealField(in.Record.Key, in.AppID, id, "original_name", name); err != nil {
			return nil, err
		}
		if display, err = sealField(in.Record.Key, in.AppID, id, "display_name", name); err != nil {
			return nil, err
		}
		subject = &in.Record.Subject
	} else if in.UserID != "" {
		v := string(in.UserID)
		user = &v
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO uploads (id, app_id, cid, user_id, subject_id, object_key, mime, size, sha256,
		original_name, display_name, scrub, scrub_report, encrypted) VALUES ($1, $2, $3, $4, $12, $5, $6, $7, $8, $9, $10, $11, '', $13)`,
		id, in.AppID, string(in.CID), user, ObjectKey(in.AppID, id), r.MIME, r.Size, r.SHA256, original, display, scrub,
		subject, in.Record != nil); err != nil {
		return nil, fmt.Errorf("insert upload: %w", err)
	}
	return Get(ctx, in.AppID, id)
}

// Get returns an upload.
func Get(ctx context.Context, appID, id uuid.UUID) (*Upload, error) {
	u, err := drel.NewTxRepository(drel.MustFromContext(ctx), UploadMeta).AsNoTracking().
		Where(drel.And(Uploads.AppID.Eq(appID), Uploads.ID.Eq(id))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load upload: %w", err)
	}
	if u == nil {
		return nil, ErrNotFound
	}
	return u, hydrate(ctx, appID, u)
}

// GetMany returns the uploads among the IDs, keyed by ID.
func GetMany(ctx context.Context, appID uuid.UUID, list []uuid.UUID) (map[uuid.UUID]*Upload, error) {
	out := map[uuid.UUID]*Upload{}
	if len(list) == 0 {
		return out, nil
	}
	rows, err := drel.NewTxRepository(drel.MustFromContext(ctx), UploadMeta).AsNoTracking().
		Where(drel.And(Uploads.AppID.Eq(appID), Uploads.ID.In(list...))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load uploads: %w", err)
	}
	for _, u := range rows {
		out[u.ID()] = u
	}
	return out, hydrate(ctx, appID, rows...)
}

// Attachable reports whether an upload may be attached: its scrub is done or not needed (SI-06).
func (u *Upload) Attachable() bool { return u.Scrub == ScrubDone || u.Scrub == ScrubNotNeeded }

// ReceiveFile opens a local file as a Received body with its size and SHA-256. Close removes the file.
func ReceiveFile(name string) (*Received, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return &Received{File: f, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// MarkScrubbed stores the result of a scrub: the clean size and hash, the report, and the state done.
// In a record channel the report is encrypted with the uploader's content key.
func MarkScrubbed(ctx context.Context, appID, id uuid.UUID, size int64, sha string, r Report, rec *RecordKey) (*Upload, error) {
	report := r.JSON()
	if rec != nil {
		var err error
		if report, err = sealField(rec.Key, appID, id, "scrub_report", report); err != nil {
			return nil, err
		}
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE uploads SET scrub = $3, scrub_report = $4, size = $5, sha256 = $6, updated_at = now()
		WHERE app_id = $1 AND id = $2`, appID, id, ScrubDone, report, size, sha); err != nil {
		return nil, fmt.Errorf("mark upload scrubbed: %w", err)
	}
	return Get(ctx, appID, id)
}

// DeleteRow removes the row of an upload.
func DeleteRow(ctx context.Context, appID, id uuid.UUID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM uploads WHERE app_id = $1 AND id = $2`, appID, id); err != nil {
		return fmt.Errorf("delete upload: %w", err)
	}
	return nil
}

// ReplacedName is the name that a viewer sees under the file name rule replace (§9.6): attachment-<n> with the
// extension of the original name when it is short and plain, else the extension of the type.
func ReplacedName(n int, original, mime string) string {
	ext := strings.ToLower(path.Ext(original))
	plain := len(ext) >= 2 && len(ext) <= 6
	for _, r := range strings.TrimPrefix(ext, ".") {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			plain = false
		}
	}
	if !plain {
		ext = ""
		if list, _ := mimeExtensions(mime); len(list) > 0 {
			ext = list[0]
		}
	}
	return fmt.Sprintf("attachment-%d%s", n, ext)
}

// StoredBytes is the size of every upload of an app.
func StoredBytes(ctx context.Context, appID uuid.UUID) (int64, error) {
	var n int64
	if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT coalesce(sum(size), 0) FROM uploads WHERE app_id = $1`, appID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count stored bytes: %w", err)
	}
	return n, nil
}
