// Package jobs schedules the periodic jobs of the instance so that each runs once per period on one node (§17).
package jobs

import (
	"time"

	"github.com/alternayte/drel"
)

// JobRun is the last run of one periodic job.
type JobRun struct {
	drel.Model[string] `db:"name,table=job_runs"`
	LastRunAt          time.Time `db:"last_run_at"`
	Runs               int64     `db:"runs"`
}
