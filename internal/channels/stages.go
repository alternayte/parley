package channels

import (
	"context"
	"errors"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/records"
)

// Errors of stages, upgrades and signing.
var (
	ErrStageNotForward = errors.New("a stage can only move to a later stage")
	ErrUnknownStage    = errors.New("the policy of the channel has no such stage")
	ErrCannotSign      = errors.New("the party of the member may not sign")
	ErrAlreadySigned   = errors.New("the member has signed")
)

// stageChanged sends channel.stage_changed: clients drop their cached identities of the channel (§9.3).
func stageChanged(ctx context.Context, appID uuid.UUID, cid ids.CID, reason, actor string) error {
	version, err := bumpMembers(ctx, appID, cid)
	if err != nil {
		return err
	}
	_, err = events.Append(ctx, events.Event{AppID: appID, CID: string(cid), Kind: events.ChannelStageChanged, MembersVersion: version,
		Refs: map[string]string{"reason": reason, "actor": actor}})
	return err
}

// MoveStage moves a policy channel to a later stage (§9.3). A move to the same or an earlier stage is refused.
func MoveStage(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, stage, actor string) (*Channel, error) {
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
	to := def.StageIndex(stage)
	if to < 0 {
		return nil, fmt.Errorf("%w: %s", ErrUnknownStage, stage)
	}
	if to <= def.StageIndex(ch.PolicyStage) {
		return nil, fmt.Errorf("%w: the channel is in stage %s", ErrStageNotForward, ch.PolicyStage)
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channels SET policy_stage = $3, updated_at = now() WHERE app_id = $1 AND cid = $2`,
		appID, string(cid), stage); err != nil {
		return nil, fmt.Errorf("move stage: %w", err)
	}
	actor, subject, err := rec.actorAndSubject(actor)
	if err != nil {
		return nil, err
	}
	if err := rec.append(records.Row{Kind: records.StageChanged, Subject: subject, Data: map[string]any{"from": ch.PolicyStage, "to": stage}}); err != nil {
		return nil, err
	}
	if err := audit.App(ctx, appID, actor, "channel.stage_changed", string(cid), map[string]any{"from": ch.PolicyStage, "to": stage}); err != nil {
		return nil, err
	}
	if err := stageChanged(ctx, appID, cid, "stage", actor); err != nil {
		return nil, err
	}
	return Get(ctx, appID, cid)
}

// UpgradePolicy moves a channel to another version of its template (§9.3). The upgrade applies only when nothing
// goes down at the current stage or later; otherwise the error lists each item that would.
func UpgradePolicy(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, typeTemplate uuid.UUID, version int, actor string) (*Channel, error) {
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	rec := newRecorder(ctx, keys, appID, ch)
	old, err := ch.Policy()
	if err != nil {
		return nil, err
	}
	if old == nil {
		return nil, ErrNoPolicy
	}
	tv, err := disclosure.GetVersion(ctx, appID, typeTemplate, version)
	if err != nil {
		return nil, err
	}
	if tv.Version.VersionID == *ch.PolicyVersionID {
		return ch, nil
	}
	if problems := disclosure.UpgradeProblems(old, tv.Definition, ch.PolicyStage); len(problems) > 0 {
		return nil, &DecreaseError{Summary: "the upgrade would lower disclosure", Problems: problems}
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channels SET policy_version_id = $3, policy_snapshot = $4, updated_at = now()
		WHERE app_id = $1 AND cid = $2`, appID, string(cid), tv.Version.VersionID, db.JSON{Raw: tv.Version.Definition.Raw}); err != nil {
		return nil, fmt.Errorf("upgrade policy: %w", err)
	}
	actor, subject, err := rec.actorAndSubject(actor)
	if err != nil {
		return nil, err
	}
	fromVersion := 0
	if from, err := disclosure.VersionByID(ctx, appID, *ch.PolicyVersionID); err == nil {
		fromVersion = from.ID().Version
	}
	if err := rec.append(records.Row{Kind: records.PolicyUpgraded, Subject: subject,
		Data: map[string]any{"from_version": fromVersion, "to_version": tv.Version.ID().Version}}); err != nil {
		return nil, err
	}
	if err := audit.App(ctx, appID, actor, "channel.policy_upgraded", string(cid), map[string]any{
		"from_version_id": ch.PolicyVersionID.String(), "to_version_id": tv.Version.VersionID.String(), "to_version": tv.Version.ID().Version,
		"changes": disclosure.Changes(old, tv.Definition)}); err != nil {
		return nil, err
	}
	if err := stageChanged(ctx, appID, cid, "upgraded", actor); err != nil {
		return nil, err
	}
	return Get(ctx, appID, cid)
}

// Sign reveals a member to every viewer in the channel, at once and for good (§9.8).
func Sign(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid ids.CID, userID ids.UserID, actor string) (*Member, error) {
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
	m, err := GetMember(ctx, appID, cid, userID)
	if err != nil {
		return nil, err
	}
	if m.SignedAt != nil {
		return m, nil
	}
	if !def.CanSign(m.Party) {
		return nil, ErrCannotSign
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channel_members SET signed_at = now(), updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND user_id = $3`, appID, string(cid), string(userID)); err != nil {
		return nil, fmt.Errorf("sign: %w", err)
	}
	who, err := rec.ref(userID)
	if err != nil {
		return nil, err
	}
	actor, _, err = rec.actorAndSubject(actor)
	if err != nil {
		return nil, err
	}
	if err := rec.append(records.Row{Kind: records.MemberSigned, Subject: who}); err != nil {
		return nil, err
	}
	if err := audit.App(ctx, appID, actor, "channel.member_signed", string(cid), map[string]any{"user_id": who}); err != nil {
		return nil, err
	}
	if err := stageChanged(ctx, appID, cid, "signed", actor); err != nil {
		return nil, err
	}
	return GetMember(ctx, appID, cid, userID)
}
