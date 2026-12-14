package files

import (
	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

func init() {
	// Clients see upload IDs: UUIDv4 carries no time (D-23).
	drel.SetKeyGenerator(UploadMeta, func() any { return uuid.New() })
}
