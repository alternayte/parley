package disclosure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/db"
)

// Errors of policy templates.
var (
	ErrTemplateNotFound = errors.New("policy template not found")
	ErrTemplateExists   = errors.New("a policy template with this name exists")
)

// InvalidError lists every problem of a definition or of a change that would lower disclosure.
type InvalidError struct {
	Summary  string
	Problems []PolicyProblem
}

func (e *InvalidError) Error() string {
	msgs := make([]string, 0, len(e.Problems))
	for _, p := range e.Problems {
		msgs = append(msgs, p.Message)
	}
	return e.Summary + ": " + strings.Join(msgs, "; ")
}

// TemplateWithVersion is a template and its latest version.
type TemplateWithVersion struct {
	Template   *Template
	Version    *Version
	Definition *Definition
}

// CreateTemplate stores a new template with version 1.
func CreateTemplate(ctx context.Context, appID uuid.UUID, name string, d *Definition, createdBy string) (*TemplateWithVersion, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return nil, &InvalidError{Summary: "invalid policy template", Problems: []PolicyProblem{{Field: "name", Message: "name has 1 to 128 characters"}}}
	}
	if p := d.Validate(); len(p) > 0 {
		return nil, &InvalidError{Summary: "invalid policy definition", Problems: p}
	}
	if _, err := TemplateByName(ctx, appID, name); err == nil {
		return nil, ErrTemplateExists
	}
	t := &Template{Name: name, LatestVersion: 1}
	t.SetID(TemplateKey{AppID: appID, ID: uuid.New()})
	drel.NewTxRepository(drel.MustFromContext(ctx), TemplateMeta).Add(t)
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		if errors.Is(err, drel.ErrUniqueViolation) {
			return nil, ErrTemplateExists
		}
		return nil, fmt.Errorf("create policy template: %w", err)
	}
	v, err := insertVersion(ctx, appID, t.ID().ID, 1, d, createdBy)
	if err != nil {
		return nil, err
	}
	return &TemplateWithVersion{Template: t, Version: v, Definition: d}, nil
}

// AddVersion stores a new version of a template. Earlier versions do not change (REQ-DSC-003).
func AddVersion(ctx context.Context, appID, templateID uuid.UUID, d *Definition, createdBy string) (*TemplateWithVersion, error) {
	if p := d.Validate(); len(p) > 0 {
		return nil, &InvalidError{Summary: "invalid policy definition", Problems: p}
	}
	var next int
	err := drel.MustFromContext(ctx).QueryRow(ctx, `UPDATE policy_templates SET latest_version = latest_version + 1, updated_at = now()
		WHERE app_id = $1 AND id = $2 RETURNING latest_version`, appID, templateID).Scan(&next)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTemplateNotFound
		}
		return nil, fmt.Errorf("add policy version: %w", err)
	}
	v, err := insertVersion(ctx, appID, templateID, next, d, createdBy)
	if err != nil {
		return nil, err
	}
	t, err := GetTemplate(ctx, appID, templateID)
	if err != nil {
		return nil, err
	}
	return &TemplateWithVersion{Template: t, Version: v, Definition: d}, nil
}

func insertVersion(ctx context.Context, appID, templateID uuid.UUID, n int, d *Definition, createdBy string) (*Version, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("encode policy definition: %w", err)
	}
	v := &Version{VersionID: uuid.New(), Definition: db.JSON{Raw: raw}, CreatedBy: createdBy}
	v.SetID(VersionKey{AppID: appID, TemplateID: templateID, Version: n})
	drel.NewTxRepository(drel.MustFromContext(ctx), VersionMeta).Add(v)
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return nil, fmt.Errorf("store policy version: %w", err)
	}
	return v, nil
}

// GetTemplate returns a template.
func GetTemplate(ctx context.Context, appID, id uuid.UUID) (*Template, error) {
	t, err := drel.NewTxRepository(drel.MustFromContext(ctx), TemplateMeta).AsNoTracking().
		Where(drel.And(Templates.AppID.Eq(appID), Templates.ID.Eq(id))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load policy template: %w", err)
	}
	if t == nil {
		return nil, ErrTemplateNotFound
	}
	return t, nil
}

// TemplateByName returns a template by its name.
func TemplateByName(ctx context.Context, appID uuid.UUID, name string) (*Template, error) {
	t, err := drel.NewTxRepository(drel.MustFromContext(ctx), TemplateMeta).AsNoTracking().
		Where(drel.And(Templates.AppID.Eq(appID), Templates.Name.Eq(name))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load policy template: %w", err)
	}
	if t == nil {
		return nil, ErrTemplateNotFound
	}
	return t, nil
}

// ListTemplates returns the templates of an app by name.
func ListTemplates(ctx context.Context, appID uuid.UUID) ([]*Template, error) {
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), TemplateMeta).AsNoTracking().
		Where(Templates.AppID.Eq(appID)).OrderBy(Templates.Name.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list policy templates: %w", err)
	}
	return list, nil
}

// GetVersion returns one version of a template with its definition. Version 0 is the latest.
func GetVersion(ctx context.Context, appID, templateID uuid.UUID, n int) (*TemplateWithVersion, error) {
	t, err := GetTemplate(ctx, appID, templateID)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		n = t.LatestVersion
	}
	v, err := drel.NewTxRepository(drel.MustFromContext(ctx), VersionMeta).AsNoTracking().
		Where(drel.And(Versions.AppID.Eq(appID), Versions.TemplateID.Eq(templateID), Versions.Version.Eq(n))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load policy version: %w", err)
	}
	if v == nil {
		return nil, ErrTemplateNotFound
	}
	d, err := Parse(v.Definition.Raw)
	if err != nil {
		return nil, err
	}
	return &TemplateWithVersion{Template: t, Version: v, Definition: d}, nil
}

// ListVersions returns every version of a template, oldest first.
func ListVersions(ctx context.Context, appID, templateID uuid.UUID) ([]*Version, error) {
	if _, err := GetTemplate(ctx, appID, templateID); err != nil {
		return nil, err
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), VersionMeta).AsNoTracking().
		Where(drel.And(Versions.AppID.Eq(appID), Versions.TemplateID.Eq(templateID))).OrderBy(Versions.Version.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list policy versions: %w", err)
	}
	return list, nil
}

// VersionByID returns the version with a version ID (the policy_version_id of a channel).
func VersionByID(ctx context.Context, appID, versionID uuid.UUID) (*Version, error) {
	v, err := drel.NewTxRepository(drel.MustFromContext(ctx), VersionMeta).AsNoTracking().
		Where(drel.And(Versions.AppID.Eq(appID), Versions.VersionID.Eq(versionID))).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load policy version: %w", err)
	}
	if v == nil {
		return nil, ErrTemplateNotFound
	}
	return v, nil
}
