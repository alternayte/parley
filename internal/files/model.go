package files

import (
	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// Upload is a file in a channel (§5 uploads).
type Upload struct {
	drel.Model[uuid.UUID] `db:"table=uploads"`
	AppID                 uuid.UUID `db:"app_id"`
	CID                   string    `db:"cid"`
	UserID                *string   `db:"user_id"`
	SubjectID             *string   `db:"subject_id"`
	ObjectKey             string    `db:"object_key"`
	MIME                  string    `db:"mime"`
	Size                  int64     `db:"size"`
	SHA256                string    `db:"sha256"`
	OriginalName          string    `db:"original_name"`
	DisplayName           string    `db:"display_name"`
	Scrub                 string    `db:"scrub"`
	ScrubReport           string    `db:"scrub_report"`
	Encrypted             bool      `db:"encrypted"`

	opened bool // a record upload whose fields Open decrypted
}
