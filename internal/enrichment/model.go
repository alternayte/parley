package enrichment

import (
	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/db"
)

// URLPreview is the instance-wide cache of fetched previews, keyed by the SHA-256 of the URL (§11.3).
type URLPreview struct {
	drel.Model[string] `db:"url_hash,table=url_previews"`
	Data               db.JSON `db:"data"`
	Status             string  `db:"status"` // ok | failed
}
