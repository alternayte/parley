package messages_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/testkit"
	"github.com/alternayte/parley/internal/users"
)

var (
	server = messages.Caller{Server: true}
	ana    = messages.Caller{UserID: testkit.ID("ana"), AppRole: users.RoleUser}
	ben    = messages.Caller{UserID: testkit.ID("ben"), AppRole: users.RoleUser}
)

func group(t *testing.T, f *testkit.Fixture, id string, members ...string) ids.CID {
	t.Helper()
	var cid ids.CID
	f.Must(t, func(ctx context.Context) error {
		var in []channels.MemberInput
		for _, m := range members {
			in = append(in, channels.MemberInput{UserID: testkit.ID(m)})
		}
		c, err := channels.Create(ctx, f.Keys, f.Acme.ID(), channels.CreateInput{Type: "messaging", ID: id, Members: in})
		if err != nil {
			return err
		}
		cid = c.Channel.CID()
		return nil
	})
	return cid
}

func send(t *testing.T, f *testkit.Fixture, c messages.Caller, in messages.SendInput) *messages.Sent {
	t.Helper()
	var s *messages.Sent
	f.Must(t, func(ctx context.Context) error {
		var err error
		s, err = messages.Send(ctx, f.Keys, f.Acme.ID(), c, in)
		return err
	})
	return s
}

func TestSCN_CHAT_003_DistinctAndByID(t *testing.T) {
	f := testkit.NewFixture(t)
	var first, second, byID ids.CID
	f.Must(t, func(ctx context.Context) error {
		a, err := channels.Create(ctx, f.Keys, f.Acme.ID(), channels.CreateInput{Type: "messaging",
			Members: []channels.MemberInput{{UserID: testkit.ID("ana")}, {UserID: testkit.ID("ben")}}})
		if err != nil {
			return err
		}
		b, err := channels.Create(ctx, f.Keys, f.Acme.ID(), channels.CreateInput{Type: "messaging",
			Members: []channels.MemberInput{{UserID: testkit.ID("ben")}, {UserID: testkit.ID("ana")}}})
		if err != nil {
			return err
		}
		if !a.New || b.New {
			return fmt.Errorf("new flags: %v %v", a.New, b.New)
		}
		first, second = a.Channel.CID(), b.Channel.CID()
		c, err := channels.Create(ctx, f.Keys, f.Acme.ID(), channels.CreateInput{Type: "messaging", ID: "t1",
			Members: []channels.MemberInput{{UserID: testkit.ID("ana")}}})
		if err != nil {
			return err
		}
		again, err := channels.Create(ctx, f.Keys, f.Acme.ID(), channels.CreateInput{Type: "messaging", ID: "t1"})
		byID = again.Channel.CID()
		if c.Channel.CID() != byID || again.New {
			return fmt.Errorf("channel by ID: %s %s", c.Channel.CID(), byID)
		}
		return err
	})
	if first != second {
		t.Fatalf("distinct channel: %s != %s", first, second)
	}
	if byID != "messaging:t1" {
		t.Fatalf("cid = %s", byID)
	}
}

func TestSCN_CHAT_004_MaxMembersAndHidden(t *testing.T) {
	f := testkit.NewFixture(t)
	f.Must(t, func(ctx context.Context) error {
		cfg := channeltypes.DefaultConfig()
		cfg.MaxMembers = 3
		_, err := channeltypes.Create(ctx, f.Acme.ID(), channeltypes.Input{Name: "small", Config: cfg})
		return err
	})
	var cid ids.CID
	f.Must(t, func(ctx context.Context) error {
		c, err := channels.Create(ctx, f.Keys, f.Acme.ID(), channels.CreateInput{Type: "small", ID: "s",
			Members: []channels.MemberInput{{UserID: testkit.ID("ana")}, {UserID: testkit.ID("ben")}, {UserID: testkit.ID("rae")}}})
		cid = c.Channel.CID()
		return err
	})
	err := f.Do(func(ctx context.Context) error {
		_, err := channels.AddMembers(ctx, f.Keys, f.Acme.ID(), cid, []channels.MemberInput{{UserID: testkit.ID("rex")}}, "")
		return err
	})
	if !errors.Is(err, channels.ErrTooManyMembers) {
		t.Fatalf("fourth member: got %v, want too many members", err)
	}
	f.Must(t, func(ctx context.Context) error {
		return channels.SetHidden(ctx, f.Acme.ID(), cid, testkit.ID("ben"), true)
	})
	send(t, f, ana, messages.SendInput{CID: cid, Text: "hello"})
	f.Must(t, func(ctx context.Context) error {
		m, err := channels.GetMember(ctx, f.Acme.ID(), cid, testkit.ID("ben"))
		if err == nil && m.Hidden {
			return fmt.Errorf("channel is still hidden after a new message")
		}
		return err
	})
}

func TestSCN_CHAT_005_SendIdempotencyEditDeleteSeq(t *testing.T) {
	f := testkit.NewFixture(t)
	cid := group(t, f, "t1", "ana", "ben")
	a1 := send(t, f, ana, messages.SendInput{CID: cid, Text: "one", ClientMsgID: "c1"})
	a2 := send(t, f, ana, messages.SendInput{CID: cid, Text: "one again", ClientMsgID: "c1"})
	if !a1.New || a2.New || a1.Message.ID() != a2.Message.ID() || a2.Message.Seq != 1 {
		t.Fatalf("idempotent send: %+v %+v", a1, a2)
	}
	b1 := send(t, f, ben, messages.SendInput{CID: cid, Text: "bens", ClientMsgID: "c1"})
	if !b1.New || b1.Message.ID() == a1.Message.ID() || *b1.Message.UserID != string(testkit.ID("ben")) {
		t.Fatalf("ben's c1 returned ana's message")
	}
	f.Must(t, func(ctx context.Context) error {
		text := "edited"
		m, err := messages.Edit(ctx, f.Keys, f.Acme.ID(), ana, a1.Message.ID(), messages.EditInput{Text: &text})
		if err == nil && m.Revision != 2 {
			return fmt.Errorf("revision = %d", m.Revision)
		}
		return err
	})
	f.Must(t, func(ctx context.Context) error {
		m, err := messages.Delete(ctx, f.Keys, f.Acme.ID(), ana, a1.Message.ID(), false)
		if err == nil && m.Type != messages.TypeDeleted {
			return fmt.Errorf("type = %s", m.Type)
		}
		return err
	})

	// 50 concurrent sends get 50 distinct, gap-free seq values.
	cid2 := group(t, f, "t2", "ana", "ben")
	var wg sync.WaitGroup
	seqs := make(chan int64, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := f.Do(func(ctx context.Context) error {
				s, err := messages.Send(ctx, f.Keys, f.Acme.ID(), ana, messages.SendInput{CID: cid2, Text: fmt.Sprint(i)})
				if err == nil {
					seqs <- s.Message.Seq
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	close(seqs)
	seen := map[int64]bool{}
	for s := range seqs {
		seen[s] = true
	}
	for s := int64(1); s <= 50; s++ {
		if !seen[s] {
			t.Fatalf("seq %d missing; got %d distinct", s, len(seen))
		}
	}
}

func TestSCN_CHAT_006_HistoryPages(t *testing.T) {
	f := testkit.NewFixture(t)
	cid := group(t, f, "h", "ana", "ben")
	f.Must(t, func(ctx context.Context) error {
		for i := 1; i <= 250; i++ {
			if _, err := messages.Send(ctx, f.Keys, f.Acme.ID(), ana, messages.SendInput{CID: cid, Text: fmt.Sprint(i)}); err != nil {
				return err
			}
		}
		return nil
	})
	page := func(p messages.Page) []messages.Item {
		var items []messages.Item
		f.Must(t, func(ctx context.Context) error {
			ch, err := channels.Get(ctx, f.Acme.ID(), cid)
			if err != nil {
				return err
			}
			items, err = messages.History(ctx, f.Acme.ID(), ch, p, nil)
			return err
		})
		return items
	}
	check := func(name string, items []messages.Item, hi, lo int64) {
		t.Helper()
		if len(items) != int(hi-lo+1) || items[0].Seq != hi || items[len(items)-1].Seq != lo {
			t.Fatalf("%s: got %d items %d..%d, want %d..%d", name, len(items), items[0].Seq, items[len(items)-1].Seq, hi, lo)
		}
		for i, it := range items {
			if it.Message == nil || it.Message.Text != fmt.Sprint(it.Seq) || (i > 0 && items[i-1].Seq != it.Seq+1) {
				t.Fatalf("%s: item %d out of order or wrong", name, i)
			}
		}
	}
	check("latest", page(messages.Page{Limit: 50}), 250, 201)
	check("before", page(messages.Page{Before: 100, Limit: 30}), 99, 70)
	check("after", page(messages.Page{After: 200, Limit: 30}), 230, 201)
	check("around", page(messages.Page{Around: 125, Limit: 10}), 129, 120)
	err := f.Do(func(ctx context.Context) error {
		ch, _ := channels.Get(ctx, f.Acme.ID(), cid)
		_, err := messages.History(ctx, f.Acme.ID(), ch, messages.Page{Limit: 101}, nil)
		return err
	})
	if !errors.Is(err, messages.ErrInvalid) {
		t.Fatalf("limit 101: got %v, want invalid", err)
	}
	// A hard-deleted message leaves a seq.skip.
	var target *messages.Message
	f.Must(t, func(ctx context.Context) error {
		ch, _ := channels.Get(ctx, f.Acme.ID(), cid)
		items, err := messages.History(ctx, f.Acme.ID(), ch, messages.Page{Around: 10, Limit: 3}, nil)
		target = items[1].Message
		return err
	})
	f.Must(t, func(ctx context.Context) error {
		_, err := messages.Delete(ctx, f.Keys, f.Acme.ID(), server, target.ID(), true)
		return err
	})
	items := page(messages.Page{Around: target.Seq, Limit: 3})
	if items[1].Seq != target.Seq || items[1].Message != nil {
		t.Fatalf("hard-deleted seq %d is not a seq.skip", target.Seq)
	}
}

func TestSCN_CHAT_016_FreezeTruncateDelete(t *testing.T) {
	f := testkit.NewFixture(t)
	cid := group(t, f, "fz", "ana", "ben")
	send(t, f, ana, messages.SendInput{CID: cid, Text: "x"})
	f.Must(t, func(ctx context.Context) error {
		frozen := true
		_, err := channels.Update(ctx, f.Keys, f.Acme.ID(), cid, channels.Patch{Frozen: &frozen}, "")
		return err
	})
	err := f.Do(func(ctx context.Context) error {
		_, err := messages.Send(ctx, f.Keys, f.Acme.ID(), ana, messages.SendInput{CID: cid, Text: "y"})
		return err
	})
	if !errors.Is(err, messages.ErrFrozen) {
		t.Fatalf("send to frozen channel: %v", err)
	}
	f.Must(t, func(ctx context.Context) error { return messages.Truncate(ctx, f.Acme.ID(), cid) })
	f.Must(t, func(ctx context.Context) error {
		ch, _ := channels.Get(ctx, f.Acme.ID(), cid)
		items, err := messages.History(ctx, f.Acme.ID(), ch, messages.Page{}, nil)
		for _, it := range items {
			if it.Message != nil {
				return fmt.Errorf("message left after truncate")
			}
		}
		return err
	})
	f.Must(t, func(ctx context.Context) error { return channels.SoftDelete(ctx, f.Keys, f.Acme.ID(), cid, "") })
	err = f.Do(func(ctx context.Context) error {
		_, err := channels.Get(ctx, f.Acme.ID(), cid)
		return err
	})
	if !errors.Is(err, channels.ErrNotFound) {
		t.Fatalf("deleted channel: %v", err)
	}
}

func TestSCN_APP_006_DefaultGrants(t *testing.T) {
	f := testkit.NewFixture(t)
	cid := group(t, f, "g", "ana", "ben", "rae")
	m := send(t, f, ana, messages.SendInput{CID: cid, Text: "ana's"})
	err := f.Do(func(ctx context.Context) error {
		_, err := messages.Delete(ctx, f.Keys, f.Acme.ID(), ben, m.Message.ID(), false)
		return err
	})
	if !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("member deletes another user's message: %v", err)
	}
	f.Must(t, func(ctx context.Context) error {
		_, err := channels.SetRole(ctx, f.Keys, f.Acme.ID(), cid, testkit.ID("ben"), channels.RoleModerator, "")
		return err
	})
	f.Must(t, func(ctx context.Context) error {
		_, err := messages.Delete(ctx, f.Keys, f.Acme.ID(), ben, m.Message.ID(), false)
		return err
	})
	// set_party and change_stage are server-only for every default role.
	cfg := channeltypes.DefaultConfig()
	for _, role := range []string{"member", "moderator", "owner"} {
		for _, a := range []channeltypes.Action{channeltypes.SetParty, channeltypes.ChangeStage} {
			if channeltypes.Allowed(cfg, false, "admin", role, a) {
				t.Errorf("%s with app admin may %s", role, a)
			}
		}
	}
	cfg.Grants[channeltypes.RoleChannelOwner] = append(cfg.Grants[channeltypes.RoleChannelOwner], channeltypes.ChangeStage)
	if !channeltypes.Allowed(cfg, false, "user", "owner", channeltypes.ChangeStage) {
		t.Fatal("a granted change_stage is refused")
	}
}

func TestSCN_CHAT_001_Users(t *testing.T) {
	f := testkit.NewFixture(t)
	var in []users.Input
	for i := 0; i < 100; i++ {
		name := fmt.Sprint("user ", i)
		in = append(in, users.Input{ID: fmt.Sprint("bulk-", i), Name: &name})
	}
	f.Must(t, func(ctx context.Context) error {
		out, err := users.Upsert(ctx, f.Acme.ID(), in)
		if err == nil && len(out) != 100 {
			return fmt.Errorf("upserted %d", len(out))
		}
		return err
	})
	if err := f.Do(func(ctx context.Context) error {
		_, err := users.Upsert(ctx, f.Acme.ID(), append(in, users.Input{ID: "one-too-many"}))
		return err
	}); !errors.Is(err, users.ErrTooMany) {
		t.Fatalf("batch of 101: %v", err)
	}
	f.Must(t, func(ctx context.Context) error {
		img := "https://img.test/a.png"
		_, err := users.Update(ctx, f.Acme.ID(), users.Input{ID: "bulk-1", Image: &img})
		return err
	})
	f.Must(t, func(ctx context.Context) error {
		img := "https://img.test/a.png"
		var name, image string
		if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT name, image FROM users WHERE app_id = $1 AND id = 'bulk-1'`,
			f.Acme.ID()).Scan(&name, &image); err != nil {
			return err
		}
		if name != "user 1" || image != img {
			return fmt.Errorf("partial update changed other fields: %q %q", name, image)
		}
		return nil
	})
}

func TestSCN_CHAT_007_Threads(t *testing.T) {
	f := testkit.NewFixture(t)
	cid := group(t, f, "th1", "ana", "ben")
	parent := send(t, f, ana, messages.SendInput{CID: cid, Text: "parent"}).Message
	pid := parent.ID()
	send(t, f, ana, messages.SendInput{CID: cid, Text: "r1", ParentID: &pid})
	send(t, f, ben, messages.SendInput{CID: cid, Text: "r2", ParentID: &pid})
	shown := send(t, f, ben, messages.SendInput{CID: cid, Text: "r3", ParentID: &pid, ShowInChannel: true}).Message
	f.Must(t, func(ctx context.Context) error {
		p, err := messages.Get(ctx, f.Acme.ID(), pid)
		if err != nil {
			return err
		}
		if p.ReplyCount != 3 || len(p.ThreadParticipants) != 2 {
			return fmt.Errorf("reply_count %d, participants %v", p.ReplyCount, p.ThreadParticipants)
		}
		replies, err := messages.Replies(ctx, f.Acme.ID(), p, 0, 50)
		if err != nil {
			return err
		}
		if len(replies) != 3 || replies[0].Text != "r1" || replies[2].Text != "r3" {
			return fmt.Errorf("replies: %d", len(replies))
		}
		ch, err := channels.Get(ctx, f.Acme.ID(), cid)
		if err != nil {
			return err
		}
		items, err := messages.History(ctx, f.Acme.ID(), ch, messages.Page{}, nil)
		if err != nil {
			return err
		}
		var texts []string
		for _, it := range items {
			if it.Message != nil {
				texts = append(texts, it.Message.Text)
			}
		}
		if fmt.Sprint(texts) != "[r3 parent]" || items[0].Message.ID() != shown.ID() {
			return fmt.Errorf("channel history: %v", texts)
		}
		// A reply to a reply is refused: threads have one level.
		rid := shown.ID()
		if _, err := messages.Send(ctx, f.Keys, f.Acme.ID(), ana, messages.SendInput{CID: cid, Text: "x", ParentID: &rid}); !errors.Is(err, messages.ErrInvalid) {
			return fmt.Errorf("reply to reply: %v", err)
		}
		return nil
	})
}

func TestSCN_CHAT_008_Reactions(t *testing.T) {
	f := testkit.NewFixture(t)
	cid := group(t, f, "re1", "ana", "ben")
	m := send(t, f, ben, messages.SendInput{CID: cid, Text: "react to me"}).Message
	mid := m.ID()
	counts := func(ctx context.Context, viewer ids.UserID) (map[string]int, []string, error) {
		r, err := messages.LoadReactions(ctx, f.Acme.ID(), []*messages.Message{m}, []ids.UserID{viewer})
		if err != nil {
			return nil, nil, err
		}
		return r.Counts(mid), r.Own(mid, viewer), nil
	}
	f.Must(t, func(ctx context.Context) error {
		if _, err := messages.AddReaction(ctx, f.Keys, f.Acme.ID(), ana, mid, messages.ReactionInput{Type: "like"}); err != nil {
			return err
		}
		if _, err := messages.AddReaction(ctx, f.Keys, f.Acme.ID(), ana, mid, messages.ReactionInput{Type: "love"}); err != nil {
			return err
		}
		// A repeat of the same type changes nothing.
		if _, err := messages.AddReaction(ctx, f.Keys, f.Acme.ID(), ana, mid, messages.ReactionInput{Type: "like"}); err != nil {
			return err
		}
		if _, err := messages.AddReaction(ctx, f.Keys, f.Acme.ID(), ben, mid, messages.ReactionInput{Type: "like"}); err != nil {
			return err
		}
		c, own, err := counts(ctx, testkit.ID("ana"))
		if err != nil {
			return err
		}
		if fmt.Sprint(c) != "map[like:2 love:1]" || fmt.Sprint(own) != "[like love]" {
			return fmt.Errorf("counts %v own %v", c, own)
		}
		// enforce_unique replaces the user's earlier reactions.
		if _, err := messages.AddReaction(ctx, f.Keys, f.Acme.ID(), ana, mid, messages.ReactionInput{Type: "wow", EnforceUnique: true}); err != nil {
			return err
		}
		c, own, err = counts(ctx, testkit.ID("ana"))
		if err != nil {
			return err
		}
		if fmt.Sprint(c) != "map[like:1 wow:1]" || fmt.Sprint(own) != "[wow]" {
			return fmt.Errorf("after enforce_unique: counts %v own %v", c, own)
		}
		if err := messages.RemoveReaction(ctx, f.Keys, f.Acme.ID(), ana, mid, "wow", ""); err != nil {
			return err
		}
		c, own, err = counts(ctx, testkit.ID("ana"))
		if err != nil {
			return err
		}
		if fmt.Sprint(c) != "map[like:1]" || len(own) != 0 {
			return fmt.Errorf("after remove: counts %v own %v", c, own)
		}
		if _, err := messages.AddReaction(ctx, f.Keys, f.Acme.ID(), ana, mid, messages.ReactionInput{Type: strings.Repeat("x", 31)}); !errors.Is(err, messages.ErrInvalid) {
			return fmt.Errorf("long type: %v", err)
		}
		return nil
	})
}
