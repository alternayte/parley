package export

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alternayte/parley/internal/records"
)

// ReadDir reads the files of an unpacked export.
func ReadDir(dir string) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out[e.Name()] = b
	}
	return out, nil
}

// VerifyFiles checks an unpacked full export of a record channel offline: every file against SHA256SUMS, then the
// hash chain of record_log.ndjson and the anchor signatures with the instance public key (§10.5).
func VerifyFiles(files map[string][]byte, pub ed25519.PublicKey) (records.ChainReport, error) {
	sums, ok := files["SHA256SUMS"]
	if !ok {
		return records.ChainReport{}, errors.New("the export has no SHA256SUMS")
	}
	for _, l := range strings.Split(strings.TrimSpace(string(sums)), "\n") {
		sum, name, ok := strings.Cut(l, "  ")
		if !ok {
			return records.ChainReport{}, fmt.Errorf("SHA256SUMS has a bad line %q", l)
		}
		b, ok := files[name]
		if !ok {
			return records.ChainReport{}, fmt.Errorf("the export has no %s", name)
		}
		h := sha256.Sum256(b)
		if hex.EncodeToString(h[:]) != sum {
			return records.ChainReport{}, fmt.Errorf("%s does not match SHA256SUMS", name)
		}
	}
	logRows, ok := files["record_log.ndjson"]
	if !ok {
		return records.ChainReport{}, errors.New("the export has no record_log.ndjson: export with view full and include_record")
	}
	rows, err := readLines[records.LogRow](logRows)
	if err != nil {
		return records.ChainReport{}, fmt.Errorf("read record_log.ndjson: %w", err)
	}
	anchors, err := readLines[records.Anchor](files["anchors.ndjson"])
	if err != nil {
		return records.ChainReport{}, fmt.Errorf("read anchors.ndjson: %w", err)
	}
	cid := ""
	if len(rows) > 0 {
		cid = rows[0].CID
	}
	return records.VerifyRows(cid, rows, anchors, pub), nil
}

func readLines[T any](b []byte) ([]T, error) {
	var out []T
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var v T
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, sc.Err()
}
