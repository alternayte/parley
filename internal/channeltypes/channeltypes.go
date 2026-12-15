// Package channeltypes holds channel types, their grants and the permission check.
package channeltypes

import (
	"context"
	"errors"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/ids"
)

// Errors of the channel types feature.
var (
	ErrNotFound = errors.New("channel type not found")
	ErrExists   = errors.New("a channel type with this name exists")
	ErrInUse    = errors.New("the channel type has channels: delete them first")
)

type cacheKey struct {
	app  uuid.UUID
	name string
}

// Get returns a channel type. A transaction reads each type once: a send needs it in several steps. Callers must not
// change the returned value.
func Get(ctx context.Context, appID uuid.UUID, name string) (*ChannelType, error) {
	key := cacheKey{appID, name}
	if v, ok := db.Cache(ctx).Get(key); ok {
		return v.(*ChannelType), nil
	}
	ct, err := drel.NewTxRepository(drel.MustFromContext(ctx), ChannelTypeMeta).AsNoTracking().
		Where(drel.And(ChannelTypes.AppID.Eq(appID), ChannelTypes.Name.Eq(name))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load channel type: %w", err)
	}
	if ct == nil {
		return nil, ErrNotFound
	}
	db.Cache(ctx).Put(key, ct)
	return ct, nil
}

// List returns every channel type of an app by name.
func List(ctx context.Context, appID uuid.UUID) ([]*ChannelType, error) {
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), ChannelTypeMeta).AsNoTracking().
		Where(ChannelTypes.AppID.Eq(appID)).OrderBy(ChannelTypes.Name.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list channel types: %w", err)
	}
	return list, nil
}

// Input creates or changes a channel type.
type Input struct {
	Name             string
	Config           Config
	PolicyTemplateID *uuid.UUID
	Record           bool
}

// Create adds a channel type.
func Create(ctx context.Context, appID uuid.UUID, in Input) (*ChannelType, error) {
	if !ids.TypeNamePattern.MatchString(in.Name) {
		return nil, &InvalidError{Problems: []string{"name must have 1 to 64 characters of a-z, 0-9, _ and -"}}
	}
	if err := in.Config.Validate(); err != nil {
		return nil, err
	}
	if _, err := Get(ctx, appID, in.Name); err == nil {
		return nil, ErrExists
	}
	ct := &ChannelType{Config: in.Config, PolicyTemplateID: in.PolicyTemplateID, Record: in.Record, Revision: 1}
	ct.SetID(Key{AppID: appID, Name: in.Name})
	drel.NewTxRepository(drel.MustFromContext(ctx), ChannelTypeMeta).Add(ct)
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		if errors.Is(err, drel.ErrUniqueViolation) {
			return nil, ErrExists
		}
		return nil, fmt.Errorf("create channel type: %w", err)
	}
	return ct, nil
}

// Update replaces the configuration of a channel type. Record and policy cannot change after creation.
func Update(ctx context.Context, appID uuid.UUID, name string, cfg Config) (*ChannelType, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	ct, err := drel.NewTxRepository(drel.MustFromContext(ctx), ChannelTypeMeta).
		Where(drel.And(ChannelTypes.AppID.Eq(appID), ChannelTypes.Name.Eq(name))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load channel type: %w", err)
	}
	if ct == nil {
		return nil, ErrNotFound
	}
	ct.Config = cfg
	ct.Revision++
	db.Cache(ctx).Forget(cacheKey{appID, name})
	return ct, nil
}

// Delete removes a channel type that has no channels. hasChannels reports whether channels use it.
func Delete(ctx context.Context, appID uuid.UUID, name string, hasChannels bool) error {
	if hasChannels {
		return ErrInUse
	}
	db.Cache(ctx).Forget(cacheKey{appID, name})
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM channel_types WHERE app_id = $1 AND name = $2`, appID, name)
	if err != nil {
		return fmt.Errorf("delete channel type: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnsureDefault creates the standard `messaging` type of a new app.
func EnsureDefault(ctx context.Context, appID uuid.UUID) error {
	if _, err := Get(ctx, appID, "messaging"); err == nil {
		return nil
	}
	_, err := Create(ctx, appID, Input{Name: "messaging", Config: DefaultConfig()})
	return err
}
