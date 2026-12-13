package disclosure

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/alternayte/parley/internal/ids"
)

// Policy is a policy snapshot of a channel (§9.1). The full engine arrives with policy templates; until a channel
// carries a valid snapshot, every subject below self renders hidden (fail closed, SI-03).
type Policy struct {
	HiddenLabel string
}

func (p *Policy) resolve(viewer ids.UserID, subject Profile, view *ChannelView) ParticipantRef {
	logResolverError(view, viewer, subject.UserID, "no matrix for this channel")
	return HiddenRef(p.HiddenLabel)
}

func hashID(id ids.UserID) string {
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:6])
}
