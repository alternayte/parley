package app

import (
	"encoding/json"

	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

type MemberView struct { // want `PRL001: MemberView.Owner is a \*github.com/alternayte/parley/internal/users.User` `PRL001: MemberView.Inviter is a user ID` `PRL001: MemberView.Extra has type map\[string\]any` `PRL001: MemberView.Nested\[\].Who is a user ID`
	User    disclosure.ParticipantRef `json:"user"`
	Owner   *users.User               `json:"owner"`
	Inviter ids.UserID                `json:"inviter"`
	Me      ids.UserID                `json:"me" parley:"recipient"`
	Extra   map[string]any            `json:"extra"`
	Custom  json.RawMessage           `json:"custom" parley:"opaque"`
	Nested  []Inner                   `json:"nested"`
}

func (MemberView) parleyPayload() {}

type Inner struct {
	Who ids.UserID `json:"who"`
}

type Wrapper struct { // want `PRL001: Wrapper.Items\[\].Who is a user ID`
	Items []Inner `json:"items"`
}

func (*Wrapper) parleyPayload() {}

// The app package may encode payloads (Huma's encoder).
func Encode(v MemberView) ([]byte, error) { return json.Marshal(v) }
