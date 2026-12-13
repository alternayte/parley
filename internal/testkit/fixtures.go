package testkit

import (
	"context"
	"testing"

	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

// Person is a fixture user of §23 with a canary ID, name and email.
type Person struct {
	Label string
	ID    ids.UserID
	Name  string
	Email string
	Role  string
}

// People are the users of app acme (§23 fixtures).
var People = map[string]Person{
	"ana": {"ana", "u_cnry7f3a_ana", "Cnry7f3a Ana Quill", "cnry7f3a.ana@acme.test", users.RoleUser},
	"rae": {"rae", "u_cnry91c2_rae", "Cnry91c2 Rae Voss", "cnry91c2.rae@acme.test", users.RoleUser},
	"rex": {"rex", "u_cnry5d0e_rex", "Cnry5d0e Rex Doyle", "cnry5d0e.rex@acme.test", users.RoleUser},
	"eve": {"eve", "u_cnry2b8f_eve", "Cnry2b8f Eve Lund", "cnry2b8f.eve@acme.test", users.RoleUser},
	"ben": {"ben", "ben", "Ben Hart", "ben@acme.test", users.RoleUser},
	"mia": {"mia", "mia", "Mia Stone", "mia@acme.test", users.RoleModerator},
}

// Fixture is app acme with its users and the messaging type, plus app other with mallory.
type Fixture struct {
	*Env
	Acme  App
	Other App
}

// NewFixture builds the §23 base fixture.
func NewFixture(t testing.TB) *Fixture {
	t.Helper()
	env := New(t)
	f := &Fixture{Env: env, Acme: env.CreateApp(t, "acme"), Other: env.CreateApp(t, "other")}
	env.InApp(t, f.Acme, func(ctx context.Context) error {
		var in []users.Input
		for _, p := range People {
			p := p
			in = append(in, users.Input{ID: string(p.ID), Name: &p.Name, Email: &p.Email, Role: &p.Role})
		}
		if _, err := users.Upsert(ctx, f.Acme.ID(), in); err != nil {
			return err
		}
		return channeltypes.EnsureDefault(ctx, f.Acme.ID())
	})
	env.InApp(t, f.Other, func(ctx context.Context) error {
		name := "Mallory"
		if _, err := users.Upsert(ctx, f.Other.ID(), []users.Input{{ID: "mallory", Name: &name}}); err != nil {
			return err
		}
		return channeltypes.EnsureDefault(ctx, f.Other.ID())
	})
	return f
}

// ID returns the user ID of a fixture label.
func ID(label string) ids.UserID { return People[label].ID }

// Do runs fn in an acme transaction and returns its error.
func (f *Fixture) Do(fn func(ctx context.Context) error) error {
	return f.DB.InApp(context.Background(), f.Acme.ID(), fn)
}

// Must runs fn in an acme transaction and fails the test on error.
func (f *Fixture) Must(t testing.TB, fn func(ctx context.Context) error) {
	t.Helper()
	if err := f.Do(fn); err != nil {
		t.Fatal(err)
	}
}
