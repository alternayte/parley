package disclosure

import (
	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
)

// TemplateKey is the primary key of a policy template.
type TemplateKey struct {
	AppID uuid.UUID `db:"app_id"`
	ID    uuid.UUID `db:"id"`
}

// Template is a named, versioned policy template (§5 policy_templates).
type Template struct {
	drel.Model[TemplateKey] `db:"table=policy_templates"`
	Name                    string `db:"name"`
	LatestVersion           int    `db:"latest_version"`
}

// VersionKey is the primary key of a policy template version.
type VersionKey struct {
	AppID      uuid.UUID `db:"app_id"`
	TemplateID uuid.UUID `db:"template_id"`
	Version    int       `db:"version"`
}

// Version is one immutable version of a template (§5 policy_template_versions).
type Version struct {
	drel.Model[VersionKey] `db:"table=policy_template_versions"`
	VersionID              uuid.UUID `db:"version_id"`
	Definition             db.JSON   `db:"definition"`
	CreatedBy              string    `db:"created_by"`
}
