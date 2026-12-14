package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/jackc/pgx/v5"
)

// Claim records a run of a job when its last run is at least one period old, and reports whether the caller must
// run it now. It runs in the caller's instance transaction: when the job fails and the transaction rolls back, the
// run is not recorded and the job is due again. The row lock makes it once per period across all nodes.
func Claim(ctx context.Context, name string, every time.Duration) (bool, error) {
	var runs int64
	err := drel.MustFromContext(ctx).QueryRow(ctx, `
		INSERT INTO job_runs (name, last_run_at, runs) VALUES ($1, now(), 1)
		ON CONFLICT (name) DO UPDATE SET last_run_at = now(), runs = job_runs.runs + 1, updated_at = now()
			WHERE job_runs.last_run_at <= now() - make_interval(secs => $2)
		RETURNING runs`, name, every.Seconds()).Scan(&runs)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim job %s: %w", name, err)
	}
	return true, nil
}
