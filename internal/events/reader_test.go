package events_test

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/testkit"
)

// TestMain captures every log line of the package and fails it when a secret appears in one (SCN-CORE-010).
func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// A range read in pages returns each event once: the first page reads by xid, the later ones seek by ID, and an
// event whose transaction was open when the range began comes in the next range.
func TestReadPagesEachEventOnce(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	ctx := context.Background()
	a := dbtest.Conn(t, f.DBT.AdminDSN)
	b := dbtest.Conn(t, f.DBT.AdminDSN)
	const add = `INSERT INTO parley.event_log (app_id, cid, kind, dispatch_partition) VALUES ($1, 'messaging:pages', 'message.new', 0) RETURNING id`

	read := func(c events.Cursor) (rows []events.Row, next events.Cursor) {
		t.Helper()
		if err := f.DB.AsInstanceReader(ctx, func(ctx context.Context) error {
			var err error
			rows, next, err = events.Read(ctx, c, events.Filter{Partition: 0}, 2)
			return err
		}, drel.WithIsolation(drel.RepeatableRead)); err != nil {
			t.Fatal(err)
		}
		return rows, next
	}
	var cur events.Cursor
	if err := f.DB.AsInstanceReader(ctx, func(ctx context.Context) error {
		var err error
		cur, err = events.Now(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// An event in a transaction that stays open while the first range is read.
	tx, err := b.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var late int64
	if err := tx.QueryRow(ctx, add, f.Acme.ID()).Scan(&late); err != nil {
		t.Fatal(err)
	}
	want := []int64{late}
	for range 5 {
		var id int64
		if err := a.QueryRow(ctx, add, f.Acme.ID()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
	}

	var got []int64
	rows, cur := read(cur) // the first page takes the range's snapshot, with the open transaction in it
	for _, r := range rows {
		got = append(got, r.ID)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		rows, cur = read(cur)
		for _, r := range rows {
			got = append(got, r.ID)
		}
		if len(rows) == 0 && cur.Cur == "" && slices.Contains(got, late) {
			break
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("read %v, want each of %v once", got, want)
	}
}
