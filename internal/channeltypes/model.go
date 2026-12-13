package channeltypes

import (
	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// Key is the primary key of a channel type.
type Key struct {
	AppID uuid.UUID `db:"app_id"`
	Name  string    `db:"name"`
}

// ChannelType is a named configuration for channels (§5 channel_types).
type ChannelType struct {
	drel.Model[Key]  `db:"table=channel_types"`
	Config           Config     `db:"config"`
	PolicyTemplateID *uuid.UUID `db:"policy_template_id"`
	Record           bool       `db:"record"`
	Revision         int        `db:"revision"`
}
