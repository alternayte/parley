package app

import (
	"context"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/delivery"
	enrichment "github.com/alternayte/parley/internal/enrichment"
	jobs "github.com/alternayte/parley/internal/jobs"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/privacy"
	"github.com/alternayte/parley/internal/records/export"
	"github.com/alternayte/parley/internal/usage"
)

// jobLock keys of the periodic jobs (each runs on one node at a time).
const (
	jobPartitions int64 = 7283420001
	jobAuthClean  int64 = 7283420002
	jobIdemClean  int64 = 7283420003
	jobPreviews   int64 = 7283420004
	jobRetention  int64 = 7283420005
	jobAnchors    int64 = 7283420006
	jobExports    int64 = 7283420007
	jobAppShred   int64 = 7283420008
	jobDeliveries int64 = 7283420009
	jobNotifyTTL  int64 = 7283420010
	jobDigests    int64 = 7283420011
	jobUsage      int64 = 7283420012
	jobUsagePeak  int64 = 7283420013
	jobTelemetry  int64 = 7283420014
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
		s.appJob(ctx, jobRetention, 24*time.Hour, "retention", func(ctx context.Context, app uuid.UUID) error {
			objects, err := privacy.Retention(ctx, s.DB.InAppFunc(app), app, time.Now())
			s.dropObjects(ctx, objects)
			return err
		})
		s.appJob(ctx, jobExports, time.Minute, "exports", func(ctx context.Context, app uuid.UUID) error {
			var pending []uuid.UUID
			var expired []string
			if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
				var err error
				if expired, err = export.Expired(ctx, app); err != nil {
					return err
				}
				// A node that stopped left these: the node that took the request runs it within seconds.
				pending, err = export.Pending(ctx, app, 2*time.Minute)
				return err
			}); err != nil {
				return err
			}
			s.dropObjects(ctx, expired)
			for _, id := range pending {
				if err := s.runExport(ctx, app, id); err != nil {
					return err
				}
			}
			return nil
		})
		s.appJob(ctx, jobAnchors, 24*time.Hour, "record_anchors", func(ctx context.Context, app uuid.UUID) error {
			_, err := privacy.Anchor(ctx, s.DB.InAppFunc(app), app, s.Anchor)
			return err
		})
		s.appsJob(ctx, jobAppShred, 24*time.Hour, "app_shred", func(ctx context.Context) ([]uuid.UUID, error) {
			return privacy.DueApps(ctx, time.Now())
		}, func(ctx context.Context, app uuid.UUID) error {
			return privacy.ShredApp(ctx, s.DB.InAppFunc(app), s.Keys, app, s.Store.Delete)
		})
		s.appJob(ctx, jobDeliveries, time.Hour, "deliveries_log_cleanup", func(ctx context.Context, app uuid.UUID) error {
			for {
				var n int64
				if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
					var err error
					n, err = delivery.PurgeLog(ctx)
					return err
				}); err != nil || n < 1000 {
					return err
				}
			}
		})
		s.appJob(ctx, jobNotifyTTL, time.Hour, "notification_expiry", func(ctx context.Context, app uuid.UUID) error {
			for {
				var n int
				if err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
					var err error
					n, err = notifications.DeleteExpired(ctx, app, 1000)
					return err
				}); err != nil || n < 1000 {
					return err
				}
			}
		})
		s.appJob(ctx, jobUsagePeak, time.Minute, "usage_peak", func(ctx context.Context, app uuid.UUID) error {
			return s.DB.InApp(ctx, app, func(ctx context.Context) error { return usage.SamplePeak(ctx, app, time.Now()) })
		})
		// Yesterday too, so a day closes with the counts of its last minutes.
		s.appJob(ctx, jobUsage, 10*time.Minute, "usage", func(ctx context.Context, app uuid.UUID) error {
			now := time.Now()
			return s.DB.InApp(ctx, app, func(ctx context.Context) error {
				if err := usage.Rollup(ctx, app, now.AddDate(0, 0, -1), now); err != nil {
					return err
				}
				return usage.Rollup(ctx, app, now, now)
			})
		})
		if s.telemetryOn() {
			s.sendDailyTelemetry(ctx)
		}
		s.appJob(ctx, jobDigests, time.Minute, "email_digests", func(ctx context.Context, app uuid.UUID) error {
			_, err := s.SendDigests(ctx, app)
			return err
		})
		// Every worker node exports the dead deliver rows (§12.1); the count is one indexed read.
		if err := s.DB.InInstance(ctx, func(ctx context.Context) error {
			n, err := delivery.DeadRows(ctx)
			s.Metrics.DeadDeliveries.Set(float64(n))
			return err
		}); err != nil && ctx.Err() == nil {
			s.Log.Warn("count dead deliveries", "error", err)
		}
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

// sendDailyTelemetry sends one report per day across the instance (REQ-CORE-009). The claim commits before the call,
// so a slow endpoint holds no transaction open.
func (s *Server) sendDailyTelemetry(ctx context.Context) {
	due := false
	s.job(ctx, jobTelemetry, 24*time.Hour, "telemetry", func(context.Context) error {
		due = true
		return nil
	})
	if !due {
		return
	}
	res, err := s.SendTelemetry(ctx, time.Now())
	switch {
	case err != nil:
		s.Log.ErrorContext(ctx, "telemetry report failed", "error", err)
	case !res.OK:
		s.Log.WarnContext(ctx, "telemetry report failed", "error", res.Error, "next_action", res.NextAction)
	}
}

// appJob runs fn for every app once per period. The claim runs in the instance transaction of job; the work runs
// after its commit, in transactions of its own, so a long run holds no transaction open.
func (s *Server) appJob(ctx context.Context, key int64, every time.Duration, name string, fn func(ctx context.Context, app uuid.UUID) error) {
	s.appsJob(ctx, key, every, name, func(ctx context.Context) ([]uuid.UUID, error) {
		list, err := apps.List(ctx)
		out := make([]uuid.UUID, 0, len(list))
		for _, a := range list {
			out = append(out, a.ID())
		}
		return out, err
	}, fn)
}

// appsJob is appJob over the apps that list returns.
func (s *Server) appsJob(ctx context.Context, key int64, every time.Duration, name string, list func(ctx context.Context) ([]uuid.UUID, error),
	fn func(ctx context.Context, app uuid.UUID) error) {
	var ids []uuid.UUID
	s.job(ctx, key, every, name, func(ctx context.Context) error {
		var err error
		ids, err = list(ctx)
		return err
	})
	for _, a := range ids {
		if err := fn(ctx, a); err != nil {
			if ctx.Err() != nil {
				return
			}
			s.Log.Error("job failed", "job", name, "app_id", a, "error", err)
			s.Metrics.JobRuns.WithLabelValues(name, "error").Inc()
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

// SendDigests queues the email digests that are due in an app (§13.3), 500 per transaction, and returns how many.
// The delay is the app's override, else the instance settings, else 30 minutes.
func (s *Server) SendDigests(ctx context.Context, app uuid.UUID) (int, error) {
	var delay time.Duration
	if err := s.DB.InInstance(ctx, func(ctx context.Context) error {
		var err error
		delay, _, err = delivery.DigestDelay(ctx, s.Keys, nil)
		return err
	}, drel.WithReadOnly()); err != nil {
		return 0, err
	}
	total := 0
	for {
		var n int
		err := s.DB.InApp(ctx, app, func(ctx context.Context) error {
			own, ok, err := delivery.DigestDelay(ctx, s.Keys, &app)
			if err != nil {
				return err
			}
			if ok {
				delay = own
			}
			n, err = delivery.QueueDigests(ctx, app, delay, 500)
			return err
		})
		total += n
		if err != nil || n < 500 {
			return total, err
		}
	}
}
