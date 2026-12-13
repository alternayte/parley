package delivery_test

import (
	"context"
	"time"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
)

func setMute(ctx context.Context, f *testkit.Fixture, cid ids.CID, who string, until *time.Time) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channel_members SET muted_until = $3 WHERE cid = $1 AND user_id = $2`,
		string(cid), string(testkit.ID(who)), until)
	return err
}
