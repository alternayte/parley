package delivery

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	gomail "github.com/wneessen/go-mail"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/outbound"
)

// SMTP TLS modes (§13.3).
const (
	TLSStartTLS = "starttls" // STARTTLS is required
	TLSImplicit = "tls"      // TLS from the first byte (port 465)
	TLSNone     = "none"     // no TLS: only for a local relay
)

// DefaultDigestDelay is the time a message waits unread before it goes into a digest (§13.3).
const DefaultDigestDelay = 30

var (
	// ErrEmailNotSet is returned when no SMTP settings apply.
	ErrEmailNotSet = errors.New("no SMTP settings are set")
	// ErrInvalidEmail is returned for SMTP settings that break a value rule.
	ErrInvalidEmail = errors.New("invalid SMTP settings")
)

// SMTP is the sealed part of the email settings.
type SMTP struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	TLS      string `json:"tls"`
}

// EmailSettings are the SMTP settings of the instance (AppID nil) or of one app.
type EmailSettings struct {
	AppID          *uuid.UUID
	SMTP           SMTP
	From           string
	DigestDelayMin int
	TestedAt       *time.Time
	TestResult     string
	UpdatedAt      time.Time
}

// EmailInput changes email settings; nil fields keep their value. A create needs host and from.
type EmailInput struct {
	Host           *string
	Port           *int
	Username       *string
	Password       *string
	TLS            *string
	From           *string
	DigestDelayMin *int
}

func emailAAD(appID uuid.UUID) []byte {
	if appID == uuid.Nil {
		return []byte("parley:email_settings:instance")
	}
	return []byte("parley:email_settings:app:" + appID.String())
}

func (in EmailInput) apply(s *EmailSettings) error {
	bad := func(msg string) error { return fmt.Errorf("%w: %s", ErrInvalidEmail, msg) }
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&s.SMTP.Host, in.Host)
	set(&s.SMTP.Username, in.Username)
	set(&s.SMTP.TLS, in.TLS)
	set(&s.From, in.From)
	if in.Password != nil {
		s.SMTP.Password = *in.Password
	}
	if in.Port != nil {
		s.SMTP.Port = *in.Port
	}
	if in.DigestDelayMin != nil {
		s.DigestDelayMin = *in.DigestDelayMin
	}
	if s.SMTP.TLS == "" {
		s.SMTP.TLS = TLSStartTLS
	}
	if s.SMTP.Port == 0 {
		s.SMTP.Port = map[string]int{TLSStartTLS: 587, TLSImplicit: 465, TLSNone: 25}[s.SMTP.TLS]
	}
	if s.DigestDelayMin == 0 {
		s.DigestDelayMin = DefaultDigestDelay
	}
	switch {
	case s.SMTP.Host == "" || strings.ContainsAny(s.SMTP.Host, " /:@"):
		return bad("host must be a host name or an IP address")
	case s.SMTP.Port < 1 || s.SMTP.Port > 65535:
		return bad("port must be 1 to 65535")
	case s.SMTP.TLS != TLSStartTLS && s.SMTP.TLS != TLSImplicit && s.SMTP.TLS != TLSNone:
		return bad("tls must be starttls, tls or none")
	case s.DigestDelayMin < 1 || s.DigestDelayMin > 1440:
		return bad("digest_delay_min must be 1 to 1440")
	case s.SMTP.Password != "" && s.SMTP.Username == "":
		return bad("a password needs a username")
	}
	if a, err := mail.ParseAddress(s.From); err != nil || a.Address == "" {
		return bad("from must be an email address, such as Acme <chat@acme.test>")
	}
	return nil
}

// scopeID is the key under which the settings are sealed: the app, or uuid.Nil for the instance.
func scopeID(appID *uuid.UUID) uuid.UUID {
	if appID == nil {
		return uuid.Nil
	}
	return *appID
}

// GetEmail reads the settings of the scope of the transaction: the app's override when appID is set (the
// transaction runs in that app), else the instance settings (an instance transaction).
func GetEmail(ctx context.Context, keys *apps.Keyring, appID *uuid.UUID) (*EmailSettings, error) {
	s := &EmailSettings{AppID: appID}
	var sealed apps.Sealed
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT smtp, nonce, key_version, from_address, digest_delay_min,
		tested_at, test_result, updated_at FROM email_settings WHERE app_id IS NOT DISTINCT FROM $1`, appID).
		Scan(&sealed.Ciphertext, &sealed.Nonce, &sealed.KeyVersion, &s.From, &s.DigestDelayMin, &s.TestedAt, &s.TestResult, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEmailNotSet
	}
	if err != nil {
		return nil, fmt.Errorf("load email settings: %w", err)
	}
	plain, err := keys.Open(ctx, scopeID(appID), sealed, emailAAD(scopeID(appID)))
	if err != nil {
		return nil, fmt.Errorf("open email settings: %w", err)
	}
	if err := json.Unmarshal(plain, &s.SMTP); err != nil {
		return nil, fmt.Errorf("decode email settings: %w", err)
	}
	return s, nil
}

// PutEmail creates or changes the settings of a scope. A change clears the last test result. check, when set,
// refuses the host (the outbound guard for an app override, SI-12).
func PutEmail(ctx context.Context, keys *apps.Keyring, appID *uuid.UUID, in EmailInput, check func(context.Context, string) error, actor string) (*EmailSettings, error) {
	s, err := GetEmail(ctx, keys, appID)
	created := errors.Is(err, ErrEmailNotSet)
	if created {
		s, err = &EmailSettings{AppID: appID}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := in.apply(s); err != nil {
		return nil, err
	}
	if check != nil {
		if err := check(ctx, s.SMTP.Host); err != nil {
			return nil, fmt.Errorf("%w: host: %s", ErrInvalidEmail, outbound.Describe(err))
		}
	}
	plain, err := json.Marshal(s.SMTP)
	if err != nil {
		return nil, err
	}
	sealed, err := keys.Seal(ctx, scopeID(appID), plain, emailAAD(scopeID(appID)))
	if err != nil {
		return nil, err
	}
	scope := "app"
	if appID == nil {
		scope = "instance"
	}
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM email_settings WHERE app_id IS NOT DISTINCT FROM $1`, appID); err != nil {
		return nil, fmt.Errorf("store email settings: %w", err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO email_settings (scope, app_id, smtp, nonce, key_version, from_address, digest_delay_min)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING updated_at`,
		scope, appID, sealed.Ciphertext, sealed.Nonce, sealed.KeyVersion, s.From, s.DigestDelayMin).Scan(&s.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("store email settings: %w", err)
	}
	s.TestedAt, s.TestResult = nil, ""
	action := "email_settings.updated"
	if created {
		action = "email_settings.created"
	}
	details := map[string]any{"host": s.SMTP.Host, "port": s.SMTP.Port, "tls": s.SMTP.TLS, "from": s.From}
	return s, audit.Write(ctx, audit.Entry{AppID: appID, Actor: actor, Action: action, Target: "email_settings", Details: details})
}

// DeleteEmail removes the settings of a scope.
func DeleteEmail(ctx context.Context, appID *uuid.UUID, actor string) error {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM email_settings WHERE app_id IS NOT DISTINCT FROM $1`, appID)
	if err != nil {
		return fmt.Errorf("delete email settings: %w", err)
	}
	if n == 0 {
		return ErrEmailNotSet
	}
	return audit.Write(ctx, audit.Entry{AppID: appID, Actor: actor, Action: "email_settings.deleted", Target: "email_settings"})
}

// recordEmailTest stores the result of a test of the settings of a scope.
func recordEmailTest(ctx context.Context, appID *uuid.UUID, result string) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE email_settings SET tested_at = now(), test_result = $2
		WHERE app_id IS NOT DISTINCT FROM $1`, appID, result)
	return err
}

// Mailer sends email through SMTP settings. Guard, when set, checks every address it connects to (an app override,
// SI-12); the instance settings use RootCAs and a plain dialer, since the operator sets them.
type Mailer struct {
	Guard   *outbound.Guard
	RootCAs *x509.CertPool
}

// Email is one message to send.
type Email struct {
	To      string
	Subject string
	Text    string
	HTML    string
	Headers map[string]string
}

func (m Mailer) client(s *EmailSettings) (*gomail.Client, error) {
	opts := []gomail.Option{gomail.WithPort(s.SMTP.Port), gomail.WithTimeout(15 * time.Second),
		gomail.WithTLSConfig(&tls.Config{ServerName: s.SMTP.Host, RootCAs: m.RootCAs, MinVersion: tls.VersionTLS12})}
	switch s.SMTP.TLS {
	case TLSImplicit:
		opts = append(opts, gomail.WithSSL())
	case TLSNone:
		opts = append(opts, gomail.WithTLSPolicy(gomail.NoTLS))
	default:
		opts = append(opts, gomail.WithTLSPolicy(gomail.TLSMandatory))
	}
	if s.SMTP.Username != "" {
		opts = append(opts, gomail.WithSMTPAuth(gomail.SMTPAuthAutoDiscover), gomail.WithUsername(s.SMTP.Username), gomail.WithPassword(s.SMTP.Password))
	}
	if m.Guard != nil {
		opts = append(opts, gomail.WithDialContextFunc(m.Guard.DialContext))
	}
	return gomail.NewClient(s.SMTP.Host, opts...)
}

// Check connects, says EHLO, starts TLS and logs in as the settings say, then quits without a message.
func (m Mailer) Check(ctx context.Context, s *EmailSettings) error {
	c, err := m.client(s)
	if err != nil {
		return err
	}
	if err := c.DialWithContext(ctx); err != nil {
		return smtpError(s, err)
	}
	return c.Close()
}

// Send sends one email. temporary reports a failure that a later try may not have.
func (m Mailer) Send(ctx context.Context, s *EmailSettings, e Email) (temporary bool, err error) {
	c, err := m.client(s)
	if err != nil {
		return false, err
	}
	msg := gomail.NewMsg()
	if err := msg.From(s.From); err != nil {
		return false, fmt.Errorf("from: %w", err)
	}
	if err := msg.To(e.To); err != nil {
		return false, fmt.Errorf("the recipient address: %w", err)
	}
	msg.Subject(e.Subject)
	msg.SetDate()
	msg.SetMessageID()
	for k, v := range e.Headers {
		msg.SetGenHeader(gomail.Header(k), v)
	}
	msg.SetBodyString(gomail.TypeTextPlain, e.Text)
	if e.HTML != "" {
		msg.AddAlternativeString(gomail.TypeTextHTML, e.HTML)
	}
	err = c.DialAndSendWithContext(ctx, msg)
	if err == nil {
		return false, nil
	}
	var se *gomail.SendError
	if errors.As(err, &se) && !se.IsTemp() && se.ErrorCode() >= 500 {
		return false, smtpError(s, err)
	}
	return true, smtpError(s, err)
}

// smtpError names the server in an SMTP failure, without the password.
func smtpError(s *EmailSettings, err error) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("SMTP server %s:%d did not answer in time", s.SMTP.Host, s.SMTP.Port)
	}
	return fmt.Errorf("SMTP server %s: %s", net.JoinHostPort(s.SMTP.Host, strconv.Itoa(s.SMTP.Port)), outbound.Describe(err))
}

// EmailAction is the one next step for a failed SMTP call.
func EmailAction(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "auth") || strings.Contains(msg, "535"):
		return "Check the SMTP username and password, then save them again."
	case strings.Contains(msg, "tls") || strings.Contains(msg, "TLS") || strings.Contains(msg, "certificate"):
		return "Check the tls mode: starttls for port 587, tls for port 465. A private CA goes in PARLEY_EXTRA_CA_FILE."
	case strings.Contains(msg, "refused") || strings.Contains(msg, "in time") || strings.Contains(msg, "no such host"):
		return "Check the SMTP host and port, and that Parley can reach them."
	default:
		return "Check the SMTP settings with your mail provider, then test again."
	}
}
