package records

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Anchor is a signed chain head (§10.4).
type Anchor struct {
	AppID     uuid.UUID `json:"app_id"`
	CID       string    `json:"cid"`
	RSeq      int64     `json:"rseq"`
	Hash      []byte    `json:"hash"`
	SignedAt  time.Time `json:"signed_at"`
	Signature []byte    `json:"signature"`
	// PublicKey is the key of the instance that signed the anchor when it is not this instance: an anchor that
	// came with an imported app (REQ-OPS-005). Empty for anchors of this instance.
	PublicKey []byte `json:"public_key,omitempty"`
}

// anchorMessage is the byte string that an anchor signs.
func anchorMessage(a Anchor) []byte {
	return []byte("parley-anchor-v1\n" + a.AppID.String() + "\n" + a.CID + "\n" + strconv.FormatInt(a.RSeq, 10) + "\n" +
		hex.EncodeToString(a.Hash) + "\n" + a.SignedAt.UTC().Format(time.RFC3339Nano))
}

// ChainReport is the result of a chain check.
type ChainReport struct {
	CID     string `json:"cid"`
	Rows    int64  `json:"rows"`
	Head    string `json:"head" doc:"The hash of the last row, hex"`
	Anchors int    `json:"anchors" doc:"The number of anchors checked"`
	// ForeignKeys lists the public keys (base64) of other instances that signed anchors of an imported app. Compare
	// them with the output of parley record public-key on that instance.
	ForeignKeys []string `json:"foreign_keys,omitempty" doc:"Public keys (base64) of other instances that signed anchors of an imported app"`
	Valid       bool     `json:"valid"`
	// BrokenRSeq is the first row whose link or hash is wrong, or the row of the first bad anchor.
	BrokenRSeq int64  `json:"broken_rseq,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// VerifyRows recomputes a chain and checks every anchor against it with the anchor public key.
func VerifyRows(cid string, rows []LogRow, anchors []Anchor, pub ed25519.PublicKey) ChainReport {
	rep := ChainReport{CID: cid, Rows: int64(len(rows)), Valid: true}
	prev := make([]byte, sha256.Size)
	byRSeq := map[int64][]byte{}
	fail := func(rseq int64, reason string) ChainReport {
		rep.Valid, rep.BrokenRSeq, rep.Reason = false, rseq, reason
		return rep
	}
	for i, r := range rows {
		if r.RSeq != int64(i+1) {
			return fail(int64(i+1), "a row is missing")
		}
		if !bytes.Equal(r.PrevHash, prev) {
			return fail(r.RSeq, "prev_hash does not match the hash of the row before")
		}
		h, err := Hash(r)
		if err != nil || !bytes.Equal(h, r.Hash) {
			return fail(r.RSeq, "the row does not match its hash")
		}
		prev = r.Hash
		byRSeq[r.RSeq] = r.Hash
	}
	rep.Head = hex.EncodeToString(prev)
	for _, a := range anchors {
		rep.Anchors++
		if h := byRSeq[a.RSeq]; h == nil || !bytes.Equal(h, a.Hash) {
			return fail(a.RSeq, "an anchor does not match the chain")
		}
		key := pub
		if len(a.PublicKey) > 0 {
			key = ed25519.PublicKey(a.PublicKey)
			if k := base64.StdEncoding.EncodeToString(a.PublicKey); !slices.Contains(rep.ForeignKeys, k) {
				rep.ForeignKeys = append(rep.ForeignKeys, k)
			}
		}
		if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, anchorMessage(a), a.Signature) {
			return fail(a.RSeq, "an anchor signature is not valid")
		}
	}
	return rep
}

// Anchors returns the anchors of a channel in rseq order.
func Anchors(ctx context.Context, appID uuid.UUID, cid string) ([]Anchor, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT app_id, cid, rseq, hash, signed_at, signature, public_key FROM record_anchors
		WHERE app_id = $1 AND cid = $2 ORDER BY rseq, signed_at`, appID, cid)
	if err != nil {
		return nil, fmt.Errorf("read anchors: %w", err)
	}
	defer rows.Close()
	var out []Anchor
	for rows.Next() {
		var a Anchor
		if err := rows.Scan(&a.AppID, &a.CID, &a.RSeq, &a.Hash, &a.SignedAt, &a.Signature, &a.PublicKey); err != nil {
			return nil, fmt.Errorf("read anchors: %w", err)
		}
		a.SignedAt = a.SignedAt.UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// Verify checks the chain and the anchors of one channel (§10.4).
func Verify(ctx context.Context, appID uuid.UUID, cid string, pub ed25519.PublicKey) (ChainReport, error) {
	rows, err := Log(ctx, appID, cid)
	if err != nil {
		return ChainReport{}, err
	}
	anchors, err := Anchors(ctx, appID, cid)
	if err != nil {
		return ChainReport{}, err
	}
	return VerifyRows(cid, rows, anchors, pub), nil
}

// AnchorHead signs the head of a channel's chain with the instance anchor key, when the head has no anchor yet.
// It returns false when there is nothing new to sign.
func AnchorHead(ctx context.Context, appID uuid.UUID, cid string, key ed25519.PrivateKey) (bool, error) {
	if key == nil {
		return false, nil
	}
	tx := drel.MustFromContext(ctx)
	var a Anchor
	err := tx.QueryRow(ctx, `SELECT rseq, hash FROM record_log WHERE app_id = $1 AND cid = $2 ORDER BY rseq DESC LIMIT 1`,
		appID, cid).Scan(&a.RSeq, &a.Hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read record head: %w", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM record_anchors WHERE app_id = $1 AND cid = $2 AND rseq = $3)`,
		appID, cid, a.RSeq).Scan(&exists); err != nil {
		return false, fmt.Errorf("read anchors: %w", err)
	}
	if exists {
		return false, nil
	}
	a.AppID, a.CID, a.SignedAt = appID, cid, time.Now().UTC().Truncate(time.Microsecond)
	a.Signature = ed25519.Sign(key, anchorMessage(a))
	if _, err := tx.Exec(ctx, `INSERT INTO record_anchors (app_id, cid, rseq, hash, signed_at, signature) VALUES ($1, $2, $3, $4, $5, $6)`,
		appID, cid, a.RSeq, a.Hash, a.SignedAt, a.Signature); err != nil {
		return false, fmt.Errorf("store anchor: %w", err)
	}
	return true, nil
}

// ChangedChannels lists the record channels of the app of the transaction whose head has no anchor.
func ChangedChannels(ctx context.Context, appID uuid.UUID) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT h.cid FROM (
			SELECT DISTINCT ON (cid) cid, rseq FROM record_log WHERE app_id = $1 ORDER BY cid, rseq DESC) h
		WHERE NOT EXISTS (SELECT 1 FROM record_anchors a WHERE a.app_id = $1 AND a.cid = h.cid AND a.rseq = h.rseq)`, appID)
	if err != nil {
		return nil, fmt.Errorf("list changed record channels: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, err
		}
		out = append(out, cid)
	}
	return out, rows.Err()
}

// LoadAnchorKey reads the instance anchor key (PARLEY_ANCHOR_KEY or PARLEY_ANCHOR_KEY_FILE): the base64 of a
// 32-byte Ed25519 seed. With neither set it returns nil: the node signs no anchors.
func LoadAnchorKey(value, file string) (ed25519.PrivateKey, error) {
	if value == "" && file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read PARLEY_ANCHOR_KEY_FILE: %w", err)
		}
		value = strings.TrimSpace(string(b))
	}
	if value == "" {
		return nil, nil
	}
	seed, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("PARLEY_ANCHOR_KEY must be the base64 of 32 random bytes")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
