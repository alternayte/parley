package app

import (
	"context"
	"time"

	"github.com/alternayte/drel"
	"github.com/alternayte/parley/internal/apps"
	enrichment "github.com/alternayte/parley/internal/enrichment"
	jobs "github.com/alternayte/parley/internal/jobs"
)

// jobLock keys of the periodic jobs (each runs on one node at a time).
const (
	jobPartitions int64 = 7283420001
	jobAuthClean  int64 = 7283420002
	jobIdemClean  int64 = 7283420003
	jobPreviews   int64 = 7283420004
)

// runJobs runs the periodic jobs of the worker role: an advisory lock keeps two nodes from running a job at the same
// time, and job_runs makes it run once per period across the instance (§17).
func runJobs(ctx context.Context, s *Server) error {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		s.job(ctx, jobPartitions, time.Hour, "partitions", func(ctx context.Context) error {
			tx := drel.MustFromContext(ctx)
			if _, err := tx.Exec(ctx, `SELECT ensure_event_partitions()`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `SELECT drop_event_partitions(now() - interval '30 days')`)
			return err
		})
		s.job(ctx, jobAuthClean, time.Hour, "auth_cleanup", func(ctx context.Context) error {
			return s.Accounts.Auth.Cleanup(ctx)
		})
		s.job(ctx, jobPreviews, time.Hour, "preview_cache_cleanup", func(ctx context.Context) error {
			return enrichment.Purge(ctx)
		})
		s.job(ctx, jobIdemClean, time.Hour, "idempotency_cleanup", func(ctx context.Context) error {
			list, err := apps.List(ctx)
			if err != nil {
				return err
			}
			for _, a := range list {
				if err := s.DB.InApp(ctx, a.ID(), func(ctx context.Context) error { return apps.PurgeIdempotency(ctx, a.ID()) }); err != nil {
					return err
				}
			}
			return nil
		})
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (s *Server) job(ctx context.Context, key int64, every time.Duration, name string, fn func(context.Context) error) {
	ran := false
	err := s.DB.InInstance(ctx, func(ctx context.Context) error {
		ok, err := drel.MustFromContext(ctx).TryAdvisoryLock(ctx, key)
		if err != nil || !ok {
			return err // another node runs it now
		}
		if ok, err = jobs.Claim(ctx, name, every); err != nil || !ok {
			return err // it ran in this period, maybe on another node
		}
		ran = true
		return fn(ctx)
	})
	result := "ok"
	if err == nil && !ran {
		result = "skipped"
	}
	if err != nil {
		if ctx.Err() != nil {
			return // the node stops
		}
		result = "error"
		s.Log.Error("job failed", "job", name, "error", err)
	}
	s.Metrics.JobRuns.WithLabelValues(name, result).Inc()
}
