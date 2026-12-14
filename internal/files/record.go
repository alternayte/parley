package files

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/records"
)

// Uploads in record channels (§10.1): the object and the name, display name and scrub report columns are
// encrypted with the uploader's content key. The object is cut in chunks of 64 KB; each chunk is sealed with
// AES-256-GCM and its index (and whether it is the last) in the associated data.

// ChunkSize is the plaintext size of one chunk of an encrypted object.
const ChunkSize = 64 << 10

// RecordKey is the subject and content key of the uploader in a record channel.
type RecordKey struct {
	Subject string
	Key     []byte
}

const sealedPrefix = "enc:v1:"

func fieldAAD(appID, id uuid.UUID, field string) []byte {
	return []byte("parley:upload:" + appID.String() + ":" + id.String() + ":" + field)
}

func sealField(key []byte, appID, id uuid.UUID, field, value string) (string, error) {
	ct, nonce, err := apps.Seal(key, []byte(value), fieldAAD(appID, id, field))
	if err != nil {
		return "", err
	}
	return sealedPrefix + base64.StdEncoding.EncodeToString(nonce) + ":" + base64.StdEncoding.EncodeToString(ct), nil
}

func openField(key []byte, appID, id uuid.UUID, field, value string) (string, error) {
	rest, ok := strings.CutPrefix(value, sealedPrefix)
	if !ok {
		return value, nil
	}
	n, c, _ := strings.Cut(rest, ":")
	nonce, err1 := base64.StdEncoding.DecodeString(n)
	ct, err2 := base64.StdEncoding.DecodeString(c)
	if err1 != nil || err2 != nil {
		return "", errors.New("an encrypted upload field is not valid")
	}
	plain, err := apps.Open(key, ct, nonce, fieldAAD(appID, id, field))
	return string(plain), err
}

func chunkAAD(appID, id uuid.UUID, index uint64, last bool) []byte {
	b := fieldAAD(appID, id, "chunk")
	b = binary.BigEndian.AppendUint64(b, index)
	if last {
		return append(b, 1)
	}
	return append(b, 0)
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// EncryptObject writes the chunk-encrypted form of a file to a new temporary file. The caller closes and removes it.
func EncryptObject(key []byte, appID, id uuid.UUID, in io.Reader, size int64) (*os.File, int64, error) {
	aead, err := gcm(key)
	if err != nil {
		return nil, 0, err
	}
	out, err := os.CreateTemp("", "parley-sealed-*")
	if err != nil {
		return nil, 0, err
	}
	fail := func(err error) (*os.File, int64, error) {
		out.Close()
		os.Remove(out.Name())
		return nil, 0, err
	}
	buf := make([]byte, ChunkSize)
	var written int64
	var index uint64
	remaining := size
	for {
		n := int64(ChunkSize)
		if remaining < n {
			n = remaining
		}
		if _, err := io.ReadFull(in, buf[:n]); err != nil {
			return fail(fmt.Errorf("read upload: %w", err))
		}
		remaining -= n
		last := remaining == 0
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return fail(err)
		}
		sealed := aead.Seal(nonce, nonce, buf[:n], chunkAAD(appID, id, index, last))
		if _, err := out.Write(sealed); err != nil {
			return fail(fmt.Errorf("write sealed upload: %w", err))
		}
		written += int64(len(sealed))
		index++
		if last {
			break
		}
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	return out, written, nil
}

// DecryptReader streams the plaintext of a chunk-encrypted object. A changed, reordered or cut object fails.
func DecryptReader(key []byte, appID, id uuid.UUID, in io.Reader) (io.Reader, error) {
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		sealedSize := aead.NonceSize() + ChunkSize + aead.Overhead()
		buf := make([]byte, sealedSize+1)
		var index uint64
		have := 0
		for {
			n, err := io.ReadFull(in, buf[have:])
			have += n
			eof := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
			if err != nil && !eof {
				pw.CloseWithError(err)
				return
			}
			chunk := have
			if !eof {
				chunk = sealedSize // more follows: this chunk is full and not the last
			}
			if chunk < aead.NonceSize()+aead.Overhead() {
				pw.CloseWithError(errors.New("the encrypted upload is cut"))
				return
			}
			plain, oerr := aead.Open(nil, buf[:aead.NonceSize()], buf[aead.NonceSize():chunk], chunkAAD(appID, id, index, eof))
			if oerr != nil {
				pw.CloseWithError(errors.New("the encrypted upload does not open"))
				return
			}
			if _, werr := pw.Write(plain); werr != nil {
				return
			}
			if eof {
				_ = pw.Close() // a pipe writer's Close always returns nil
				return
			}
			have = copy(buf, buf[chunk:have])
			index++
		}
	}()
	return pr, nil
}

// hydrate maps the subjects of record uploads to user IDs. An erased uploader maps to nothing.
func hydrate(ctx context.Context, appID uuid.UUID, list ...*Upload) error {
	byCID := map[string][]*Upload{}
	for _, u := range list {
		if u != nil && u.Encrypted {
			byCID[u.CID] = append(byCID[u.CID], u)
		}
	}
	for cid, us := range byCID {
		var subjects []string
		for _, u := range us {
			if u.SubjectID != nil {
				subjects = append(subjects, *u.SubjectID)
			}
		}
		users, err := records.Users(ctx, appID, cid, subjects)
		if err != nil {
			return err
		}
		for _, u := range us {
			u.UserID = nil
			if u.SubjectID != nil {
				if id, ok := users[*u.SubjectID]; ok {
					v := string(id)
					u.UserID = &v
				}
			}
		}
	}
	return nil
}

// OpenNames decrypts the names and scrub reports of record uploads. An upload whose uploader is erased keeps empty names.
func OpenNames(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, list map[uuid.UUID]*Upload) error {
	for _, u := range list {
		if err := OpenOne(ctx, keys, appID, u); err != nil {
			return err
		}
	}
	return nil
}

// OpenOne decrypts the names and the scrub report of one record upload.
func OpenOne(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, u *Upload) error {
	if u == nil || !u.Encrypted || u.opened {
		return nil
	}
	u.opened = true
	key, err := u.contentKey(ctx, keys)
	if errors.Is(err, records.ErrErased) {
		u.OriginalName, u.DisplayName, u.ScrubReport = "", "", ""
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		v    *string
	}{{"original_name", &u.OriginalName}, {"display_name", &u.DisplayName}, {"scrub_report", &u.ScrubReport}} {
		plain, err := openField(key, appID, u.ID(), f.name, *f.v)
		if err != nil {
			return fmt.Errorf("open upload %s: %w", u.ID(), err)
		}
		*f.v = plain
	}
	return nil
}

func (u *Upload) contentKey(ctx context.Context, keys *apps.Keyring) ([]byte, error) {
	if u.SubjectID == nil {
		return nil, records.ErrErased
	}
	return records.ContentKey(ctx, keys, u.AppID, u.CID, *u.SubjectID)
}

// ObjectKeyFor returns the content key that opens the object of an upload, or nil for a plain object.
// ErrNotFound means the uploader is erased: the object cannot be read.
func ObjectKeyFor(ctx context.Context, keys *apps.Keyring, u *Upload) ([]byte, error) {
	if !u.Encrypted {
		return nil, nil
	}
	key, err := u.contentKey(ctx, keys)
	if errors.Is(err, records.ErrErased) {
		return nil, ErrNotFound
	}
	return key, err
}
