package auth_test

import (
	"context"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/testkit"
)

func envSecrets(ctx context.Context, _ *testkit.Env, a testkit.App) ([]apps.SecretInfo, error) {
	return apps.Secrets(ctx, a.ID())
}
