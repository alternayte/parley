package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sideshow/apns2/token"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/users"
)

// Errors of push providers.
var (
	ErrProviderNotFound = errors.New("push provider not found")
	ErrInvalidProvider  = errors.New("invalid push provider")
	ErrProviderExists   = errors.New("a push provider of this kind and name exists")
)

// ProviderInfo holds the fields of a provider that are not secret.
type ProviderInfo struct {
	KeyID       string `json:"key_id,omitempty"`
	TeamID      string `json:"team_id,omitempty"`
	BundleID    string `json:"bundle_id,omitempty"`
	Environment string `json:"environment,omitempty"` // sandbox | production
	ProjectID   string `json:"project_id,omitempty"`
	ClientEmail string `json:"client_email,omitempty"`
	Subject     string `json:"subject,omitempty"`
	PublicKey   string `json:"public_key,omitempty"`
}

// ProviderSecrets holds the credentials of a provider. They are stored only encrypted (D-13, SI-07).
type ProviderSecrets struct {
	APNs struct {
		KeyP8 string `json:"key_p8,omitempty"`
	} `json:"apns"`
	FCM struct {
		ServiceAccount json.RawMessage `json:"service_account,omitempty"`
	} `json:"fcm"`
	WebPush struct {
		PrivateKey string `json:"private_key,omitempty"`
	} `json:"webpush"`
}

// Provider is the push setting of one kind of an app (§13.2).
type Provider struct {
	AppID      uuid.UUID
	ID         uuid.UUID
	Kind       string
	Name       string
	Info       ProviderInfo
	sealed     apps.Sealed
	TestedAt   *time.Time
	TestResult string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ProviderInput holds the fields of a provider create or change. A nil field is not changed.
type ProviderInput struct {
	Name *string
	// APNs
	KeyP8       *string
	KeyID       *string
	TeamID      *string
	BundleID    *string
	Environment *string
	// FCM
	ServiceAccount json.RawMessage
	// Web Push: Parley makes the VAPID key pair at create.
	Subject *string
}

func providerAAD(appID, id uuid.UUID) []byte {
	return []byte("parley:push_provider:" + appID.String() + ":" + id.String())
}

var providerName = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidProvider, fmt.Sprintf(format, a...))
}

// apply puts the input into a provider and its secrets and checks the result.
func (in ProviderInput) apply(p *Provider, s *ProviderSecrets) error {
	if in.Name != nil {
		p.Name = *in.Name
	}
	if !providerName.MatchString(p.Name) {
		return bad("name needs 1 to 64 characters of a-z, 0-9, _ and -")
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	switch p.Kind {
	case users.DeviceAPNs:
		set(&s.APNs.KeyP8, in.KeyP8)
		set(&p.Info.KeyID, in.KeyID)
		set(&p.Info.TeamID, in.TeamID)
		set(&p.Info.BundleID, in.BundleID)
		set(&p.Info.Environment, in.Environment)
		if p.Info.Environment == "" {
			p.Info.Environment = "production"
		}
		switch {
		case s.APNs.KeyP8 == "":
			return bad("apns needs key_p8: the .p8 key from the Apple developer account")
		case len(p.Info.KeyID) != 10:
			return bad("apns key_id has 10 characters: the ID of the .p8 key")
		case len(p.Info.TeamID) != 10:
			return bad("apns team_id has 10 characters: the ID of the Apple developer team")
		case p.Info.BundleID == "":
			return bad("apns needs bundle_id: the bundle ID of the iOS app")
		case p.Info.Environment != "sandbox" && p.Info.Environment != "production":
			return bad("apns environment is sandbox or production")
		}
		if _, err := token.AuthKeyFromBytes([]byte(s.APNs.KeyP8)); err != nil {
			return bad("apns key_p8 is not a .p8 key: give the whole file, with its BEGIN and END lines")
		}
	case users.DeviceFCM:
		if in.ServiceAccount != nil {
			s.FCM.ServiceAccount = in.ServiceAccount
		}
		var sa struct {
			Type        string `json:"type"`
			ProjectID   string `json:"project_id"`
			ClientEmail string `json:"client_email"`
			PrivateKey  string `json:"private_key"`
		}
		if len(s.FCM.ServiceAccount) == 0 || json.Unmarshal(s.FCM.ServiceAccount, &sa) != nil {
			return bad("fcm needs service_account: the JSON key file of a Google service account")
		}
		if sa.Type != "service_account" || sa.ProjectID == "" || sa.ClientEmail == "" || sa.PrivateKey == "" {
			return bad("fcm service_account must be a service account key with project_id, client_email and private_key")
		}
		p.Info.ProjectID, p.Info.ClientEmail = sa.ProjectID, sa.ClientEmail
	case users.DeviceWebPush:
		set(&p.Info.Subject, in.Subject)
		if !strings.HasPrefix(p.Info.Subject, "mailto:") && !strings.HasPrefix(p.Info.Subject, "https://") {
			return bad("webpush subject is a mailto: or https: URL that push services can use to contact the app owner")
		}
		if s.WebPush.PrivateKey == "" {
			priv, pub, err := webpush.GenerateVAPIDKeys()
			if err != nil {
				return fmt.Errorf("make VAPID keys: %w", err)
			}
			s.WebPush.PrivateKey, p.Info.PublicKey = priv, pub
		}
	default:
		return bad("kind must be apns, fcm or webpush")
	}
	return nil
}

const providerColumns = `app_id, id, kind, name, info, ciphertext, nonce, key_version, tested_at, test_result, created_at, updated_at`

func scanProvider(row interface{ Scan(...any) error }) (*Provider, error) {
	var p Provider
	var info []byte
	if err := row.Scan(&p.AppID, &p.ID, &p.Kind, &p.Name, &info, &p.sealed.Ciphertext, &p.sealed.Nonce, &p.sealed.KeyVersion,
		&p.TestedAt, &p.TestResult, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(info, &p.Info); err != nil {
		return nil, fmt.Errorf("decode provider info: %w", err)
	}
	return &p, nil
}

// Secrets decrypts the credentials of a provider.
func (p *Provider) Secrets(ctx context.Context, keys *apps.Keyring) (ProviderSecrets, error) {
	var s ProviderSecrets
	raw, err := keys.Open(ctx, p.AppID, p.sealed, providerAAD(p.AppID, p.ID))
	if err != nil {
		return s, fmt.Errorf("open provider credentials: %w", err)
	}
	return s, json.Unmarshal(raw, &s)
}

// CreateProvider stores a provider in the app transaction of ctx.
func CreateProvider(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, kind string, in ProviderInput, actor string) (*Provider, error) {
	p := &Provider{AppID: appID, ID: uuid.New(), Kind: kind, Name: "default"}
	var s ProviderSecrets
	if err := in.apply(p, &s); err != nil {
		return nil, err
	}
	if err := storeProvider(ctx, keys, p, s, true); err != nil {
		return nil, err
	}
	return p, audit.App(ctx, appID, actor, "push_provider.create", "push_provider:"+p.ID.String(), map[string]any{"kind": kind, "name": p.Name})
}

// UpdateProvider changes a provider.
func UpdateProvider(ctx context.Context, keys *apps.Keyring, appID, id uuid.UUID, in ProviderInput, actor string) (*Provider, error) {
	p, err := GetProvider(ctx, appID, id)
	if err != nil {
		return nil, err
	}
	s, err := p.Secrets(ctx, keys)
	if err != nil {
		return nil, err
	}
	if err := in.apply(p, &s); err != nil {
		return nil, err
	}
	if err := storeProvider(ctx, keys, p, s, false); err != nil {
		return nil, err
	}
	return p, audit.App(ctx, appID, actor, "push_provider.update", "push_provider:"+p.ID.String(), map[string]any{"kind": p.Kind, "name": p.Name})
}

func storeProvider(ctx context.Context, keys *apps.Keyring, p *Provider, s ProviderSecrets, insert bool) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	sealed, err := keys.Seal(ctx, p.AppID, raw, providerAAD(p.AppID, p.ID))
	if err != nil {
		return err
	}
	info, err := json.Marshal(p.Info)
	if err != nil {
		return err
	}
	p.sealed = sealed
	tx := drel.MustFromContext(ctx)
	if insert {
		err = tx.QueryRow(ctx, `INSERT INTO push_providers (app_id, id, kind, name, info, ciphertext, nonce, key_version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (app_id, kind, name) DO NOTHING RETURNING created_at, updated_at`,
			p.AppID, p.ID, p.Kind, p.Name, info, sealed.Ciphertext, sealed.Nonce, sealed.KeyVersion).Scan(&p.CreatedAt, &p.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProviderExists
		}
	} else {
		err = tx.QueryRow(ctx, `UPDATE push_providers SET name = $3, info = $4, ciphertext = $5, nonce = $6, key_version = $7,
			tested_at = NULL, test_result = '', updated_at = now() WHERE app_id = $1 AND id = $2 RETURNING updated_at`,
			p.AppID, p.ID, p.Name, info, sealed.Ciphertext, sealed.Nonce, sealed.KeyVersion).Scan(&p.UpdatedAt)
		p.TestedAt, p.TestResult = nil, ""
	}
	if err != nil && strings.Contains(err.Error(), "push_providers_app_id_kind_name_key") {
		return ErrProviderExists
	}
	if err != nil {
		return fmt.Errorf("store push provider: %w", err)
	}
	return nil
}

// GetProvider loads one provider.
func GetProvider(ctx context.Context, appID, id uuid.UUID) (*Provider, error) {
	p, err := scanProvider(drel.MustFromContext(ctx).QueryRow(ctx, `SELECT `+providerColumns+` FROM push_providers
		WHERE app_id = $1 AND id = $2`, appID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrProviderNotFound
	}
	return p, err
}

// ListProviders returns the providers of an app.
func ListProviders(ctx context.Context, appID uuid.UUID) ([]*Provider, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT `+providerColumns+` FROM push_providers WHERE app_id = $1
		ORDER BY kind, name`, appID)
	if err != nil {
		return nil, fmt.Errorf("list push providers: %w", err)
	}
	defer rows.Close()
	var out []*Provider
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteProvider removes a provider.
func DeleteProvider(ctx context.Context, appID, id uuid.UUID, actor string) error {
	p, err := GetProvider(ctx, appID, id)
	if err != nil {
		return err
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM push_providers WHERE app_id = $1 AND id = $2`, appID, id); err != nil {
		return fmt.Errorf("delete push provider: %w", err)
	}
	return audit.App(ctx, appID, actor, "push_provider.delete", "push_provider:"+id.String(), map[string]any{"kind": p.Kind, "name": p.Name})
}

// providerFor picks the provider of a device: the one that the device names, else "default", else the only one.
func providerFor(list []*Provider, d users.Device) *Provider {
	var kind []*Provider
	for _, p := range list {
		if p.Kind == d.Kind {
			kind = append(kind, p)
		}
	}
	want := d.ProviderName
	if want == "" {
		want = "default"
	}
	for _, p := range kind {
		if p.Name == want {
			return p
		}
	}
	if d.ProviderName == "" && len(kind) == 1 {
		return kind[0]
	}
	return nil
}

// ProviderTest is the answer of a provider test (principle 5).
type ProviderTest struct {
	OK         bool   `json:"ok"`
	Devices    int    `json:"devices" doc:"Devices that got a test push; 0 when the test checked only the credentials"`
	Error      string `json:"error,omitempty" doc:"What went wrong, in one plain sentence"`
	NextAction string `json:"next_action,omitempty" doc:"The one thing to do next"`
}

// TestProvider checks a provider. With a user, it sends a test push to each device of that user and kind. Without
// one, it checks the credentials: APNs and FCM with a call that sends nothing to a phone, Web Push offline.
func (d *Deliverer) TestProvider(ctx context.Context, appID, id uuid.UUID, user ids.UserID) (ProviderTest, error) {
	d.init()
	var p *Provider
	var s ProviderSecrets
	var devices []users.Device
	err := d.DB.InApp(ctx, appID, func(ctx context.Context) error {
		var err error
		if p, err = GetProvider(ctx, appID, id); err != nil {
			return err
		}
		if s, err = p.Secrets(ctx, d.Keys); err != nil {
			return err
		}
		if user == "" {
			return nil
		}
		all, err := users.Devices(ctx, d.Keys, appID, user)
		for _, dv := range all {
			if providerFor([]*Provider{p}, dv) == p {
				devices = append(devices, dv)
			}
		}
		return err
	}, drel.WithReadOnly())
	if err != nil {
		return ProviderTest{}, err
	}
	res := ProviderTest{OK: true}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	sender, err := newSender(ctx, d.Push, p, s)
	if err != nil {
		res = ProviderTest{Error: err.Error(), NextAction: providerAction(p.Kind, 0)}
	} else if user != "" {
		if len(devices) == 0 {
			res = ProviderTest{Error: "The user has no " + p.Kind + " device for this provider.",
				NextAction: "Register a device for the user in the app, then test again."}
		}
		for _, dv := range devices {
			r := sender.Send(ctx, dv, PushMessage{Title: "Parley test", Body: "Push works for this device."})
			res.Devices++
			if r.Err != nil {
				res = ProviderTest{Devices: res.Devices, Error: outbound.Describe(r.Err), NextAction: providerAction(p.Kind, r.Status)}
				break
			}
		}
	} else {
		var r PushResult
		switch sd := sender.(type) {
		case *apnsSender:
			// A token that cannot exist: APNs answers BadDeviceToken when it accepts the key.
			r = sd.Send(ctx, users.Device{Token: strings.Repeat("0", 64)}, PushMessage{Title: "Parley test"})
			if r.Status == http.StatusBadRequest && r.Invalid {
				r = PushResult{Status: http.StatusOK}
			}
		case *fcmSender:
			r = sd.check(ctx)
		}
		if r.Err != nil {
			res = ProviderTest{Error: outbound.Describe(r.Err), NextAction: providerAction(p.Kind, r.Status)}
		}
	}
	result := "ok"
	if !res.OK {
		result = res.Error
	}
	err = d.DB.InApp(ctx, appID, func(ctx context.Context) error {
		_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE push_providers SET tested_at = now(), test_result = $3
			WHERE app_id = $1 AND id = $2`, appID, id, result)
		return err
	})
	return res, err
}

// providerAction is the one next step for a failed provider call.
func providerAction(kind string, status int) string {
	switch {
	case kind == users.DeviceAPNs && status == http.StatusForbidden:
		return "Check the key ID, the team ID and the .p8 key in the Apple developer account, then save them again."
	case kind == users.DeviceAPNs && status == http.StatusBadRequest:
		return "Check that bundle_id is the bundle ID of the app and that environment matches the build (sandbox or production)."
	case kind == users.DeviceAPNs:
		return "Check that Parley can reach APNs on port 443, then test again."
	case kind == users.DeviceFCM && (status == http.StatusUnauthorized || status == http.StatusForbidden || status == 0):
		return "Make a new key for the service account in the Google Cloud console, and give it the Firebase Cloud Messaging role."
	case kind == users.DeviceFCM:
		return "Check that the Firebase project has the Cloud Messaging API on, then test again."
	}
	return "Register the device again in the browser: its subscription may be out of date."
}
