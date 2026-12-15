// Package migrations lists the migration sets of every feature, for `parley migrate` and the test harness.
package migrations

import (
	"context"
	"io/fs"
	"strings"

	apps "github.com/alternayte/parley/internal/apps/migrations"
	audit "github.com/alternayte/parley/internal/audit/migrations"
	channels "github.com/alternayte/parley/internal/channels/migrations"
	channeltypes "github.com/alternayte/parley/internal/channeltypes/migrations"
	authdash "github.com/alternayte/parley/internal/dashboard"
	dashboard "github.com/alternayte/parley/internal/dashboard/migrations"
	delivery "github.com/alternayte/parley/internal/delivery/migrations"
	disclosure "github.com/alternayte/parley/internal/disclosure/migrations"
	enrichment "github.com/alternayte/parley/internal/enrichment/migrations"
	events "github.com/alternayte/parley/internal/events/migrations"
	files "github.com/alternayte/parley/internal/files/migrations"
	hooks "github.com/alternayte/parley/internal/hooks/migrations"
	ingest "github.com/alternayte/parley/internal/ingest/migrations"
	jobs "github.com/alternayte/parley/internal/jobs/migrations"
	messages "github.com/alternayte/parley/internal/messages/migrations"
	moderation "github.com/alternayte/parley/internal/moderation/migrations"
	modrules "github.com/alternayte/parley/internal/modrules/migrations"
	notifications "github.com/alternayte/parley/internal/notifications/migrations"
	privacy "github.com/alternayte/parley/internal/privacy/migrations"
	records "github.com/alternayte/parley/internal/records/migrations"
	tokens "github.com/alternayte/parley/internal/tokens/migrations"
	usage "github.com/alternayte/parley/internal/usage/migrations"
	users "github.com/alternayte/parley/internal/users/migrations"
)

// extra holds the migration sets of the Enterprise build (ee/); the default build has none.
var extra []fs.FS

// Register adds a migration set. Call it from an init function only.
func Register(set fs.FS) { extra = append(extra, set) }

// Sets returns every migration set. drel merges them by version.
func Sets() []fs.FS {
	return append([]fs.FS{
		events.FS,
		records.FS,
		audit.FS,
		apps.FS,
		users.FS,
		disclosure.FS,
		channeltypes.FS,
		channels.FS,
		modrules.FS,
		messages.FS,
		moderation.FS,
		notifications.FS,
		files.FS,
		privacy.FS,
		enrichment.FS,
		jobs.FS,
		delivery.FS,
		hooks.FS,
		ingest.FS,
		tokens.FS,
		usage.FS,
		dashboard.FS,
	}, extra...)
}

// All returns every migration set with auth-all's units, and the statements to run after them.
// close releases the connection that exported auth-all's units.
func All(ctx context.Context, ownerDSN string) (sets []fs.FS, after []string, close func(), err error) {
	authFS, done, err := authdash.MigrationFS(ctx, authdash.Options{DSN: ownerDSN, MaxConns: 2})
	if err != nil {
		return nil, nil, nil, err
	}
	return append([]fs.FS{authFS}, Sets()...), []string{authdash.GrantSQL}, done, nil
}

// Versions lists the versions of the migrations that Parley ships in its own sets (auth-all's set is read from the
// database by All and is left out).
func Versions() ([]string, error) {
	var out []string
	for _, set := range Sets() {
		names, err := fs.Glob(set, "*.up.sql")
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			if v, _, ok := strings.Cut(n, "_"); ok {
				out = append(out, v)
			}
		}
	}
	return out, nil
}
