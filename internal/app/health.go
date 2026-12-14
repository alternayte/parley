package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/events"
)

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// Check is one readiness check.
type Check struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Reason string `json:"reason,omitempty"`
}

// ReadyChecks runs the checks that a node needs to serve (§17).
func ReadyChecks(ctx context.Context, d *db.DB) []Check {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out []Check
	add := func(name string, err error) {
		c := Check{Name: name, Pass: err == nil}
		if err != nil {
			c.Reason = err.Error()
		}
		out = append(out, c)
	}
	add("database", d.Ping(ctx))
	add("migrations", d.InInstance(ctx, func(ctx context.Context) error {
		var n int
		if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM drel_migrations`).Scan(&n); err != nil {
			return fmt.Errorf("migrations are not applied: run parley migrate")
		}
		if n == 0 {
			return fmt.Errorf("migrations are not applied: run parley migrate")
		}
		return nil
	}))
	add("queuebox_schema", d.InInstance(ctx, func(ctx context.Context) error {
		var ok bool
		if err := drel.MustFromContext(ctx).QueryRow(ctx,
			`SELECT to_regclass('queuebox.outbox') IS NOT NULL AND to_regclass('queuebox.inbox') IS NOT NULL`).Scan(&ok); err != nil || !ok {
			return fmt.Errorf("QueueBox tables are missing: start QueueBox so that it migrates schema queuebox")
		}
		return nil
	}))
	return out
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	checks := ReadyChecks(r.Context(), s.DB)
	if s.Hub != nil && s.Hub.Draining() {
		checks = append(checks, Check{Name: "draining", Pass: false, Reason: "the node is stopping"})
	}
	status := http.StatusOK
	for _, c := range checks {
		if !c.Pass {
			status = http.StatusServiceUnavailable
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"ready": status == http.StatusOK, "checks": checks})
}

// checkCursors stops the node when a stored dispatcher cursor is from the future (§17 cursor safety).
func checkCursors(ctx context.Context, d *db.DB) error {
	return d.InInstance(ctx, func(ctx context.Context) error {
		tx := drel.MustFromContext(ctx)
		var current uint64
		if err := tx.QueryRow(ctx, `SELECT pg_current_xact_id()::text::bigint`).Scan(&current); err != nil {
			return fmt.Errorf("read transaction ID: %w", err)
		}
		rows, err := tx.Query(ctx, `SELECT cursor FROM consumer_checkpoints WHERE consumer = $1`, delivery.Consumer)
		if err != nil {
			return fmt.Errorf("read checkpoints: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			c, err := events.DecodeCursor(raw)
			if err != nil {
				continue
			}
			if c.Xmax() > current+1 {
				return fmt.Errorf("a dispatcher cursor is from the future (a restored backup or a moved cluster): run parley dispatch reset")
			}
		}
		return rows.Err()
	})
}
