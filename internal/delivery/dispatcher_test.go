package delivery_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/testkit"
	"github.com/alternayte/parley/internal/users"
)

func drain(t *testing.T, f *testkit.Fixture) {
	t.Helper()
	d := &delivery.Dispatcher{DB: f.DB}
	var parts int
	if err := f.DB.InInstance(context.Background(), func(ctx context.Context) error {
		var err error
		parts, err = events.Partitions(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 50; round++ {
		total := 0
		for p := 0; p < parts; p++ {
			n, err := d.Batch(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			total += n
		}
		if total == 0 {
			return
		}
	}
	t.Fatal("dispatcher did not drain")
}

func unread(t *testing.T, f *testkit.Fixture, cid ids.CID, who string) (int, int) {
	t.Helper()
	var count, total int
	f.Must(t, func(ctx context.Context) error {
		m, err := channels.GetMember(ctx, f.Acme.ID(), cid, testkit.ID(who))
		if err != nil {
			return err
		}
		count = m.UnreadCount
		total, _, err = messages.UnreadTotal(ctx, f.Acme.ID(), testkit.ID(who))
		return err
	})
	return count, total
}

// The dispatcher applies each event once, also when batches run again (D-09, D-24).
func TestDispatcherUnreadCountersExactlyOnce(t *testing.T) {
	f := testkit.NewFixture(t)
	ana := messages.Caller{UserID: testkit.ID("ana"), AppRole: users.RoleUser}
	var cid ids.CID
	f.Must(t, func(ctx context.Context) error {
		c, err := channels.Create(ctx, f.Keys, f.Acme.ID(), channels.CreateInput{Type: "messaging", ID: "t1",
			Members: []channels.MemberInput{{UserID: testkit.ID("ana")}, {UserID: testkit.ID("ben")}}})
		cid = c.Channel.CID()
		return err
	})
	f.Must(t, func(ctx context.Context) error {
		for i := 0; i < 5; i++ {
			if _, err := messages.Send(ctx, f.Keys, f.Acme.ID(), ana, messages.SendInput{CID: cid, Text: fmt.Sprint(i),
				Mentions: []ids.UserID{testkit.ID("ben")}}); err != nil {
				return err
			}
		}
		_, err := messages.Send(ctx, f.Keys, f.Acme.ID(), ana, messages.SendInput{CID: cid, Text: "quiet", Silent: true})
		return err
	})
	drain(t, f)
	drain(t, f)
	if c, total := unread(t, f, cid, "ben"); c != 5 || total != 5 {
		t.Fatalf("ben unread = %d total %d, want 5 and 5", c, total)
	}
	if c, _ := unread(t, f, cid, "ana"); c != 0 {
		t.Fatalf("sender unread = %d", c)
	}
	f.Must(t, func(ctx context.Context) error {
		m, err := channels.GetMember(ctx, f.Acme.ID(), cid, testkit.ID("ben"))
		if err == nil && (m.UnreadMentions != 5 || m.LastVisibleSeq != 6 || m.LastVisibleAt == nil) {
			return fmt.Errorf("mentions %d last visible %d", m.UnreadMentions, m.LastVisibleSeq)
		}
		return err
	})
	f.Must(t, func(ctx context.Context) error {
		_, err := messages.MarkRead(ctx, f.Keys, f.Acme.ID(), cid, testkit.ID("ben"), 0, nil)
		return err
	})
	if c, total := unread(t, f, cid, "ben"); c != 0 || total != 0 {
		t.Fatalf("after read: %d %d", c, total)
	}
	// A read to an earlier seq recounts.
	f.Must(t, func(ctx context.Context) error {
		_, err := messages.MarkRead(ctx, f.Keys, f.Acme.ID(), cid, testkit.ID("ben"), 3, nil)
		return err
	})
	if c, _ := unread(t, f, cid, "ben"); c != 2 {
		t.Fatalf("after read to seq 3: unread %d, want 2", c)
	}
	// A muted channel does not count.
	f.Must(t, func(ctx context.Context) error {
		until := time.Now().Add(time.Hour)
		return setMute(ctx, f, cid, "ben", &until)
	})
	f.Must(t, func(ctx context.Context) error {
		_, err := messages.Send(ctx, f.Keys, f.Acme.ID(), ana, messages.SendInput{CID: cid, Text: "muted"})
		return err
	})
	drain(t, f)
	if c, total := unread(t, f, cid, "ben"); c != 2 || total != 0 {
		t.Fatalf("muted: unread %d total %d, want 2 and 0", c, total)
	}
}
