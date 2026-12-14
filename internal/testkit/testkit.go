// Package testkit builds the shared fixtures of §23 for integration tests.
package testkit

import (
	"context"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/db/dbtest"
)

// Env is one migrated database with the apps service.
type Env struct {
	Master []byte
	DBT    *dbtest.Database
	DB     *db.DB
	Apps   *apps.Service
	Keys   *apps.Keyring
}

// New returns a fresh environment.
func New(t testing.TB) *Env {
	t.Helper()
	d := dbtest.New(t)
	master, err := apps.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	SecretBytes("master key", master)
	kr, err := apps.NewKeyring(master)
	if err != nil {
		t.Fatal(err)
	}
	eng := d.Open(t)
	return &Env{Master: master, DBT: d, DB: eng, Apps: &apps.Service{DB: eng, Keys: kr}, Keys: kr}
}

// App is a created app with its first secret.
type App struct {
	*apps.App
	Secret []byte
}

// CreateApp makes an app.
func (e *Env) CreateApp(t testing.TB, name string) App {
	t.Helper()
	c, err := e.Apps.Create(context.Background(), name, "test")
	if err != nil {
		t.Fatal(err)
	}
	Secret("app secret", c.Secret)
	return App{App: c.App, Secret: []byte(c.Secret)}
}

// InApp runs fn in an app transaction and fails the test on error.
func (e *Env) InApp(t testing.TB, a App, fn func(ctx context.Context) error) {
	t.Helper()
	if err := e.DB.InApp(context.Background(), a.ID(), fn); err != nil {
		t.Fatal(err)
	}
}

// Now is the fixed time base of time-sensitive tests.
func Now() time.Time { return time.Now().UTC().Truncate(time.Second) }
