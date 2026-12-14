package delivery

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/users"
)

// TopicEmail is the outbox topic of one email digest (§13.3).
const TopicEmail = "deliver.email"

// EmailJob is the payload of a deliver.email row: references only; the deliver endpoint renders the digest at
// send time.
type EmailJob struct {
	AppID      uuid.UUID `json:"app_id"`
	UserID     string    `json:"user_id"`
	DigestID   uuid.UUID `json:"digest_id"`
	Attempt    int       `json:"attempt"`
	DeliveryID uuid.UUID `json:"delivery_id"`
}

// QueueEmail writes the row of one attempt of a digest.
func QueueEmail(ctx context.Context, j EmailJob, at time.Time) (bool, error) {
	return insertOutbox(ctx, rowID(j.DeliveryID, "", j.Attempt), TopicEmail, "email:"+j.AppID.String()+":"+j.UserID, j, at)
}

// emailMode returns the email delivery mode of an app.
func emailMode(ctx context.Context, appID uuid.UUID) (string, error) {
	a, err := apps.Get(ctx, appID)
	if err != nil {
		return "", err
	}
	if a.Settings.EmailMode == "" {
		return ModeBuiltin, nil
	}
	return a.Settings.EmailMode, nil
}

// QueueDigests claims the users of an app who are due a digest and writes a deliver.email row for each, or a
// notification.email_requested event in delegate mode. delay is the digest delay of the app's settings. It runs in
// a transaction of the app and returns the number of digests.
func QueueDigests(ctx context.Context, appID uuid.UUID, delay time.Duration, limit int) (int, error) {
	mode, err := emailMode(ctx, appID)
	if err != nil {
		return 0, err
	}
	due, err := notifications.ClaimDigests(ctx, appID, delay, limit)
	if err != nil || mode == ModeOff {
		return 0, err
	}
	for _, u := range due {
		digest := uuid.New()
		if mode == ModeDelegate {
			if _, err := events.Append(ctx, events.Event{AppID: appID, UserID: string(u), Kind: events.NotificationEmailRequested,
				Refs: map[string]string{"recipient": string(u), "digest_id": digest.String()}}); err != nil {
				return 0, err
			}
			continue
		}
		j := EmailJob{AppID: appID, UserID: string(u), DigestID: digest, DeliveryID: digest}
		if _, err := QueueEmail(ctx, j, time.Now()); err != nil {
			return 0, err
		}
	}
	return len(due), nil
}

// DigestDelay returns the digest delay of the settings of the transaction's scope (an app's override, or the
// instance with appID nil). ok is false when that scope has no settings.
func DigestDelay(ctx context.Context, keys *apps.Keyring, appID *uuid.UUID) (delay time.Duration, ok bool, err error) {
	s, err := GetEmail(ctx, keys, appID)
	if errors.Is(err, ErrEmailNotSet) {
		return DefaultDigestDelay * time.Minute, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return time.Duration(s.DigestDelayMin) * time.Minute, true, nil
}

// UnsubscribeToken is the signed token of the one-click unsubscribe link of a user (RFC 8058). It holds the app
// and the user, and a MAC with a key derived from the app's data key.
func UnsubscribeToken(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID) (string, error) {
	key, err := keys.Derive(ctx, appID, "email_unsubscribe")
	if err != nil {
		return "", err
	}
	body := appID.String() + "\x00" + string(user)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(body))
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(body)) + "." + enc.EncodeToString(m.Sum(nil)), nil
}

// ErrBadUnsubscribe is returned for an unsubscribe token that does not verify.
var ErrBadUnsubscribe = errors.New("the unsubscribe link is not valid")

// UnsubscribeApp reads the app of an unsubscribe token without checking it; VerifyUnsubscribe checks it.
func UnsubscribeApp(token string) (uuid.UUID, error) {
	body, _, ok := strings.Cut(token, ".")
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if !ok || err != nil {
		return uuid.Nil, ErrBadUnsubscribe
	}
	app, _, ok := strings.Cut(string(raw), "\x00")
	id, err := uuid.Parse(app)
	if !ok || err != nil {
		return uuid.Nil, ErrBadUnsubscribe
	}
	return id, nil
}

// VerifyUnsubscribe checks a token in a transaction of its app and returns its user.
func VerifyUnsubscribe(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, token string) (ids.UserID, error) {
	body, mac, _ := strings.Cut(token, ".")
	raw, err1 := base64.RawURLEncoding.DecodeString(body)
	got, err2 := base64.RawURLEncoding.DecodeString(mac)
	if err1 != nil || err2 != nil {
		return "", ErrBadUnsubscribe
	}
	key, err := keys.Derive(ctx, appID, "email_unsubscribe")
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	m.Write(raw)
	app, user, _ := strings.Cut(string(raw), "\x00")
	if !hmac.Equal(m.Sum(nil), got) || app != appID.String() || user == "" {
		return "", ErrBadUnsubscribe
	}
	return ids.UserID(user), nil
}

// Unsubscribe turns email digests off for the user of a verified token.
func Unsubscribe(ctx context.Context, appID uuid.UUID, user ids.UserID) error {
	p, err := notifications.PrefOf(ctx, appID, user, notifications.CategoryMessages)
	if err != nil {
		return err
	}
	p.Email = false
	return notifications.SetPrefs(ctx, appID, user, []notifications.Pref{p})
}

// digestEmail builds the text and HTML of a digest. page is the unsubscribe page that the body links to; oneClick
// is the API address of the RFC 8058 header.
func digestEmail(to string, d render.DigestContent, page, oneClick string) (Email, error) {
	subject, text, html, err := render.DigestMessage(d, page)
	if err != nil {
		return Email{}, err
	}
	return Email{To: to, Subject: subject, Text: text, HTML: html, Headers: map[string]string{
		"List-Unsubscribe":      "<" + oneClick + ">",
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
	}}, nil
}

// email runs one attempt of a digest: it renders the digest for the recipient now and sends it through the app's
// SMTP override (through the outbound guard) or the instance settings.
func (d *Deliverer) email(ctx context.Context, rowID uuid.UUID, j EmailJob) error {
	user := ids.UserID(j.UserID)
	var msg Email
	var settings *EmailSettings
	override := false
	skip := ""
	err := d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
		mode, err := emailMode(ctx, j.AppID)
		if err != nil {
			return err
		}
		if mode != ModeBuiltin {
			skip = "email is " + mode + " for the app"
			return nil
		}
		u, err := users.Get(ctx, j.AppID, user)
		if errors.Is(err, users.ErrNotFound) || (err == nil && (u.DeletedAt != nil || u.Email == "")) {
			skip = "the recipient no longer exists or has no email address"
			return nil
		}
		if err != nil {
			return err
		}
		p, err := notifications.PrefOf(ctx, j.AppID, user, notifications.CategoryMessages)
		if err != nil {
			return err
		}
		if !p.Email {
			skip = "the recipient turned email off"
			return nil
		}
		content, err := render.Digest(ctx, d.Keys, j.AppID, user)
		if err != nil {
			return err
		}
		if len(content.Channels) == 0 {
			skip = "nothing is unread now"
			return nil
		}
		tok, err := UnsubscribeToken(ctx, d.Keys, j.AppID, user)
		if err != nil {
			return err
		}
		if msg, err = digestEmail(u.Email, content, d.PublicURL+"/email/unsubscribe?token="+tok, d.PublicURL+"/v1/email/unsubscribe?token="+tok); err != nil {
			return err
		}
		settings, err = GetEmail(ctx, d.Keys, &j.AppID)
		override = err == nil
		if errors.Is(err, ErrEmailNotSet) {
			err = nil
		}
		return err
	})
	if err != nil {
		return err
	}
	log := func(status, msg string, attempt int) error {
		return d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
			if d.Results != nil {
				d.Results("email", status)
			}
			return writeLog(ctx, logRow{outbox: rowID, delivery: j.DeliveryID, target: "email:recipient", status: status, err: msg, attempt: attempt})
		})
	}
	if skip != "" {
		return log(LogSkipped, skip, j.Attempt)
	}
	if settings == nil {
		err := d.DB.InInstance(ctx, func(ctx context.Context) error {
			var err error
			settings, err = GetEmail(ctx, d.Keys, nil)
			return err
		})
		if errors.Is(err, ErrEmailNotSet) {
			return log(LogDead, "no SMTP settings are set for the app or the instance", j.Attempt)
		}
		if err != nil {
			return err
		}
	}
	mailer := Mailer{RootCAs: d.Guard.RootCAs}
	if override {
		mailer.Guard = d.Guard
	}
	temporary, err := mailer.Send(ctx, settings, msg)
	if err == nil {
		return log(LogDelivered, "", j.Attempt)
	}
	if !temporary || j.Attempt >= len(d.Schedule) {
		return log(LogDead, err.Error(), j.Attempt)
	}
	return d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
		if err := writeLog(ctx, logRow{outbox: rowID, delivery: j.DeliveryID, target: "email:recipient", status: LogFailed, err: err.Error(), attempt: j.Attempt}); err != nil {
			return err
		}
		next := j
		next.Attempt++
		_, err := QueueEmail(ctx, next, time.Now().Add(d.Schedule[j.Attempt]))
		return err
	})
}

// TestEmail sends a test email to an address with the settings of a scope and records the result.
func (d *Deliverer) TestEmail(ctx context.Context, appID *uuid.UUID, to string) (ProviderTest, error) {
	var s *EmailSettings
	load := func(ctx context.Context) error {
		var err error
		s, err = GetEmail(ctx, d.Keys, appID)
		return err
	}
	in := func(ctx context.Context, fn func(context.Context) error) error {
		if appID == nil {
			return d.DB.InInstance(ctx, fn)
		}
		return d.DB.InApp(ctx, *appID, fn)
	}
	if err := in(ctx, load); err != nil {
		return ProviderTest{}, err
	}
	mailer := Mailer{RootCAs: d.Guard.RootCAs}
	if appID != nil {
		mailer.Guard = d.Guard
	}
	res := ProviderTest{OK: true}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := mailer.Send(sctx, s, Email{To: to, Subject: "Parley test email",
		Text: "This is a test email from Parley. The SMTP settings work."}); err != nil {
		res = ProviderTest{Error: err.Error(), NextAction: EmailAction(err)}
	}
	result := "ok"
	if !res.OK {
		result = res.Error
	}
	return res, in(ctx, func(ctx context.Context) error { return recordEmailTest(ctx, appID, result) })
}

// CheckEmail checks the instance SMTP settings for parley doctor: connect, TLS and login, no message. It returns
// nil when no instance settings are set.
func CheckEmail(ctx context.Context, keys *apps.Keyring, inInstance func(context.Context, func(context.Context) error) error, mailer Mailer) error {
	var s *EmailSettings
	err := inInstance(ctx, func(ctx context.Context) error {
		var err error
		s, err = GetEmail(ctx, keys, nil)
		return err
	})
	if errors.Is(err, ErrEmailNotSet) {
		return nil
	}
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := mailer.Check(cctx, s); err != nil {
		return fmt.Errorf("%w; %s", err, EmailAction(err))
	}
	return nil
}
