package channels

import (
	"context"
	"errors"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/records"
)

// joinParty decides the party and the alias number of a member who joins a policy channel (§9.4). It returns an
// empty party when the user is already an active member. A re-join with another party must be monotonic against
// every party that the user had in the channel.
func joinParty(ctx context.Context, appID uuid.UUID, ch *Channel, def *disclosure.Definition, m MemberInput, who string) (string, int, error) {
	party := m.Party
	if party == "" && def.DefaultParty != nil {
		party = *def.DefaultParty
	}
	if party == "" {
		return "", 0, ErrPartyRequired
	}
	if !def.HasParty(party) {
		return "", 0, fmt.Errorf("%w: %s", ErrUnknownParty, party)
	}
	var active bool
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT left_at IS NULL FROM channel_members WHERE app_id = $1 AND cid = $2 AND user_id = $3`,
		appID, ch.ID().CID, string(m.UserID)).Scan(&active)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", 0, fmt.Errorf("load member: %w", err)
	}
	if active {
		return "", 0, nil
	}
	past, err := pastParties(ctx, appID, ch.CID(), who)
	if err != nil {
		return "", 0, err
	}
	for p := range past {
		if p == party {
			continue
		}
		if problems := disclosure.PartyChangeProblems(def, ch.PolicyStage, p, party); len(problems) > 0 {
			return "", 0, &DecreaseError{Summary: "a re-join with party " + party + " would show the member at a lower level", Problems: problems}
		}
	}
	alias, err := aliasFor(ctx, appID, ch.CID(), party, past)
	return party, alias, err
}

// pastParties returns each party that a user had in a channel, with its alias number.
// who is the user ID, or the subject ID in a record channel.
func pastParties(ctx context.Context, appID uuid.UUID, cid ids.CID, who string) (map[string]int, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT party, alias_no FROM party_history WHERE app_id = $1 AND cid = $2 AND user_id = $3`,
		appID, string(cid), who)
	if err != nil {
		return nil, fmt.Errorf("load party history: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var p string
		var n int
		if err := rows.Scan(&p, &n); err != nil {
			return nil, fmt.Errorf("load party history: %w", err)
		}
		out[p] = n
	}
	return out, rows.Err()
}

// aliasFor returns the alias number of a member in a party: the number the member had in that party before, or
// the next free number. A number is never given to another member (§9.4).
func aliasFor(ctx context.Context, appID uuid.UUID, cid ids.CID, party string, past map[string]int) (int, error) {
	if n, ok := past[party]; ok {
		return n, nil
	}
	var n int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `INSERT INTO party_counters (app_id, cid, party, next_alias_no) VALUES ($1, $2, $3, 2)
		ON CONFLICT (app_id, cid, party) DO UPDATE SET next_alias_no = party_counters.next_alias_no + 1
		RETURNING next_alias_no - 1`, appID, string(cid), party).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("next alias number: %w", err)
	}
	return n, nil
}

// SetParty moves a member to another party (§9.4). The move must not lower the level at which any viewer sees the
// member, at the current stage or any later stage. It writes party_history and an audit row.
func SetParty(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, userID ids.UserID, party, actor string) (*Member, error) {
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	rec := newRecorder(ctx, keys, appID, ch)
	def, err := ch.Policy()
	if err != nil {
		return nil, err
	}
	if def == nil {
		return nil, ErrNoPolicy
	}
	if !def.HasParty(party) {
		return nil, fmt.Errorf("%w: %s", ErrUnknownParty, party)
	}
	m, err := GetMember(ctx, appID, cid, userID)
	if err != nil {
		return nil, err
	}
	if m.Party == party {
		return m, nil
	}
	who, err := rec.ref(userID)
	if err != nil {
		return nil, err
	}
	past, err := pastParties(ctx, appID, cid, who)
	if err != nil {
		return nil, err
	}
	for p := range past {
		if p == party {
			continue
		}
		if problems := disclosure.PartyChangeProblems(def, ch.PolicyStage, p, party); len(problems) > 0 {
			return nil, &DecreaseError{Summary: "the party change would show the member at a lower level", Problems: problems}
		}
	}
	alias, err := aliasFor(ctx, appID, cid, party, past)
	if err != nil {
		return nil, err
	}
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `UPDATE channel_members SET party = $4, alias_no = $5, updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND user_id = $3`, appID, string(cid), string(userID), party, alias); err != nil {
		return nil, fmt.Errorf("set party: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE party_history SET "to" = now() WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND "to" IS NULL`,
		appID, string(cid), who); err != nil {
		return nil, fmt.Errorf("close party history: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO party_history (app_id, cid, user_id, party, alias_no) VALUES ($1, $2, $3, $4, $5)`,
		appID, string(cid), who, party, alias); err != nil {
		return nil, fmt.Errorf("write party history: %w", err)
	}
	actorRef, err := rec.actor(actor)
	if err != nil {
		return nil, err
	}
	actorSubject, err := rec.subject(actor)
	if err != nil {
		return nil, err
	}
	if err := rec.append(records.Row{Kind: records.PartyAssigned, Subject: actorSubject, Target: who,
		Data: map[string]any{"party": party, "alias_no": alias}}); err != nil {
		return nil, err
	}
	if err := audit.App(ctx, appID, actorRef, "channel.party_set", string(cid),
		map[string]any{"user_id": who, "from": m.Party, "to": party}); err != nil {
		return nil, err
	}
	version, err := bumpMembers(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.MemberUpdated, MembersVersion: version,
		Refs: map[string]string{"member": who, "actor": actorRef}}); err != nil {
		return nil, err
	}
	return GetMember(ctx, appID, cid, userID)
}
