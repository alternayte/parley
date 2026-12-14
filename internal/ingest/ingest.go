// Package ingest runs operator commands that enter through the QueueBox pull source parley-ingest (§12.4).
//
// Each command runs in a drel transaction that first claims its ID in drel's inbox (D-07): a redelivery after a
// crash finds the claim and does nothing. The command itself runs through a function from app, so it follows the
// same rules as the server API.
package ingest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/alternayte/drel"
	queuebox "github.com/alternayte/queuebox/clients/go"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib" // the pgx driver of the pull client's database/sql connection

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/db"
)

// Source is the QueueBox source of ingest commands.
const Source = "parley-ingest"

// handlerName is the drel inbox handler of ingest.
const handlerName = "ingest"

// ErrPermanent marks a command that no retry can fix: QueueBox dead-letters it with the reason.
var ErrPermanent = errors.New("permanent")

// Permanent wraps an error as permanent.
func Permanent(format string, a ...any) error {
	return fmt.Errorf("%s: %w", fmt.Sprintf(format, a...), ErrPermanent)
}

// Command is one ingest command (Appendix F).
type Command struct {
	ID    string          `json:"id"`
	AppID string          `json:"app_id"`
	Type  string          `json:"type"`
	Data  json.RawMessage `json:"data"`
}

// Types lists the command types that ingest runs.
var Types = []string{"user.upsert", "user.deactivate", "channel.upsert", "member.add", "member.remove", "member.set_party",
	"channel.stage", "message.send", "notification.create", "legal_hold.set", "legal_hold.release"}

// Worker claims ingest commands and runs them.
type Worker struct {
	SQL   *sql.DB // a parley_app connection with queuebox on its search_path, for the pull client
	DB    *db.DB
	Inbox *drel.Inbox
	Log   *slog.Logger
	// Exec runs one command in the app transaction of ctx; app gives it. An error wrapped with ErrPermanent
	// dead-letters the command. The returned function, if any, runs once after the commit.
	Exec func(ctx context.Context, appID uuid.UUID, c Command) (func(), error)
	// After runs after the commit of a command, and again for a redelivered command, so it must be idempotent: a
	// released legal hold runs the erasures that waited for it.
	After func(ctx context.Context, appID uuid.UUID, c Command) error
	// PollInterval of the pull client (default 1 s).
	PollInterval time.Duration
}

// errDuplicate stops a redelivered command: its claim exists.
var errDuplicate = errors.New("the command ran before")

// Run claims and runs commands until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	policy := queuebox.RetryPolicyFunc(func(m queuebox.Message, failure error) queuebox.FailureAction {
		if errors.Is(failure, ErrPermanent) {
			return queuebox.DeadLetter()
		}
		return queuebox.NewDefaultRetryPolicy(5, time.Second, 5*time.Minute, 0.2).Decide(m, failure)
	})
	poll := w.PollInterval
	if poll == 0 {
		poll = time.Second
	}
	qw, err := queuebox.NewInboxWorker(w.SQL, queuebox.Options{Source: Source, BatchSize: 10, MaxConcurrency: 4,
		PollInterval: poll, RetryPolicy: policy, Logger: logger{w.Log}})
	if err != nil {
		return fmt.Errorf("start the ingest worker: %w", err)
	}
	return qw.Run(ctx, func(ctx context.Context, m queuebox.Message, _ *sql.Tx) error {
		return w.Handle(ctx, m.Payload)
	})
}

// Handle runs one command body. It returns nil for a command that ran, or ran before.
func (w *Worker) Handle(ctx context.Context, payload json.RawMessage) error {
	var c Command
	if err := json.Unmarshal(payload, &c); err != nil {
		return Permanent("the command is not JSON of the form {id, app_id, type, data}")
	}
	appID, err := uuid.Parse(c.AppID)
	if err != nil {
		return Permanent("app_id is not an app ID")
	}
	if !strings.HasPrefix(c.ID, c.AppID+":") || len(c.ID) == len(c.AppID)+1 || len(c.ID) > 255 {
		return Permanent("id must have the form <app_id>:<key> with the app_id of the command")
	}
	if !slices.Contains(Types, c.Type) {
		return Permanent("the command type %q is not known", c.Type)
	}
	var allowed []string
	if err := w.DB.InInstance(ctx, func(ctx context.Context) error {
		st, _, err := apps.LoadInstanceSettings(ctx)
		allowed = st.Ingest.Apps
		return err
	}, drel.WithReadOnly()); err != nil {
		return err
	}
	if !slices.Contains(allowed, appID.String()) {
		return Permanent("the app %s is not in the instance setting ingest.apps", appID)
	}
	var done func()
	err = w.DB.InApp(ctx, appID, func(ctx context.Context) error {
		done = nil
		if err := w.Inbox.Claim(ctx, c.ID, handlerName); err != nil {
			if errors.Is(err, drel.ErrDuplicateMessage) {
				return errDuplicate
			}
			return err
		}
		var err error
		done, err = w.Exec(ctx, appID, c)
		return err
	})
	if err != nil && !errors.Is(err, errDuplicate) {
		return err
	}
	if err == nil && done != nil {
		done()
	}
	if w.After != nil {
		return w.After(ctx, appID, c)
	}
	return nil
}

// Purge deletes inbox claims older than the QueueBox inbox retention plus a day: after QueueBox deletes its row, a
// resend is a new command anyway.
func (w *Worker) Purge(ctx context.Context) (int64, error) {
	return w.Inbox.Purge(ctx, time.Now().Add(-8*24*time.Hour))
}

type logger struct{ l *slog.Logger }

func attrs(fields map[string]any) []any {
	out := make([]any, 0, 2*len(fields))
	for k, v := range fields {
		out = append(out, k, v)
	}
	return out
}

func (l logger) Info(msg string, fields map[string]any)  { l.l.Info("ingest: "+msg, attrs(fields)...) }
func (l logger) Warn(msg string, fields map[string]any)  { l.l.Warn("ingest: "+msg, attrs(fields)...) }
func (l logger) Error(msg string, fields map[string]any) { l.l.Error("ingest: "+msg, attrs(fields)...) }
