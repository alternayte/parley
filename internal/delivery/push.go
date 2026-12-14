package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/sideshow/apns2"
	"github.com/sideshow/apns2/token"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/alternayte/parley/internal/users"
)

// PushMessage is what one push shows on a device (§13.2). A badge-only push has no title and no body.
type PushMessage struct {
	Title      string
	Body       string
	Badge      int
	Data       map[string]string // IDs only: cid, message_id, notification_id
	CollapseID string
}

// PushResult is the answer of a provider for one device.
type PushResult struct {
	Status  int
	Invalid bool  // the provider says the token is no longer valid: remove the device
	Retry   bool  // a temporary failure: try again later
	Err     error // nil when the provider accepted the push
}

// PushSender sends pushes to the devices of one provider kind (§4.4: APNs, FCM, Web Push).
type PushSender interface {
	Send(ctx context.Context, d users.Device, m PushMessage) PushResult
}

// PushEnv holds the endpoints and HTTP clients of the push providers. The operator sets the endpoints; an app sets
// only its credentials, so a customer cannot point Parley at another host.
type PushEnv struct {
	APNsURL       string       // replaces the APNs hosts (tests); empty uses Apple's production and sandbox hosts
	FCMURL        string       // default https://fcm.googleapis.com
	FCMTokenURL   string       // default https://oauth2.googleapis.com/token
	Client        *http.Client // APNs, FCM and its token endpoint: proxy and extra CA (C-07)
	WebPushClient *http.Client // the outbound guard: a subscription endpoint comes from a browser (SI-12)
}

func (e PushEnv) fcmURL() string {
	if e.FCMURL != "" {
		return strings.TrimRight(e.FCMURL, "/")
	}
	return "https://fcm.googleapis.com"
}

func (e PushEnv) fcmTokenURL() string {
	if e.FCMTokenURL != "" {
		return e.FCMTokenURL
	}
	return "https://oauth2.googleapis.com/token"
}

// newSender builds the sender of a provider from its decrypted credentials.
func newSender(ctx context.Context, env PushEnv, p *Provider, c ProviderSecrets) (PushSender, error) {
	switch p.Kind {
	case users.DeviceAPNs:
		key, err := token.AuthKeyFromBytes([]byte(c.APNs.KeyP8))
		if err != nil {
			return nil, fmt.Errorf("%w: the .p8 key does not parse: %v", ErrInvalidProvider, err)
		}
		cl := apns2.NewTokenClient(&token.Token{AuthKey: key, KeyID: p.Info.KeyID, TeamID: p.Info.TeamID})
		if p.Info.Environment == "sandbox" {
			cl = cl.Development()
		} else {
			cl = cl.Production()
		}
		if env.APNsURL != "" {
			cl.Host = env.APNsURL
		}
		if env.Client != nil {
			cl.HTTPClient = env.Client
		}
		return &apnsSender{client: cl, topic: p.Info.BundleID}, nil
	case users.DeviceFCM:
		cfg, err := google.JWTConfigFromJSON(c.FCM.ServiceAccount, "https://www.googleapis.com/auth/firebase.messaging")
		if err != nil {
			return nil, fmt.Errorf("%w: the service account JSON does not parse: %v", ErrInvalidProvider, err)
		}
		cfg.TokenURL = env.fcmTokenURL() // never the token_uri of the JSON: the operator sets the endpoint
		hc := env.Client
		if hc == nil {
			hc = http.DefaultClient
		}
		ts := cfg.TokenSource(context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, hc))
		return &fcmSender{tokens: oauth2.ReuseTokenSource(nil, ts), client: hc, base: env.fcmURL(), project: p.Info.ProjectID}, nil
	case users.DeviceWebPush:
		hc := env.WebPushClient
		if hc == nil {
			return nil, errors.New("web push needs the outbound guard client")
		}
		return &webpushSender{client: hc, subject: p.Info.Subject, public: p.Info.PublicKey, private: c.WebPush.PrivateKey}, nil
	}
	return nil, fmt.Errorf("%w: kind %q", ErrInvalidProvider, p.Kind)
}

// apnsSender sends through APNs with token auth.
type apnsSender struct {
	client *apns2.Client
	topic  string
}

func (s *apnsSender) Send(ctx context.Context, d users.Device, m PushMessage) PushResult {
	aps := map[string]any{"badge": m.Badge}
	if m.Title != "" || m.Body != "" {
		aps["alert"] = map[string]string{"title": m.Title, "body": m.Body}
		aps["sound"] = "default"
	}
	payload := map[string]any{"aps": aps}
	for k, v := range m.Data {
		payload[k] = v
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return PushResult{Err: err}
	}
	n := &apns2.Notification{DeviceToken: d.Token, Topic: s.topic, Payload: body, CollapseID: m.CollapseID,
		Priority: apns2.PriorityHigh, PushType: apns2.PushTypeAlert}
	if m.Title == "" && m.Body == "" {
		n.Priority = apns2.PriorityLow
	}
	res, err := s.client.PushWithContext(ctx, n)
	if err != nil {
		return PushResult{Retry: true, Err: err}
	}
	return apnsResult(res.StatusCode, res.Reason)
}

func apnsResult(status int, reason string) PushResult {
	r := PushResult{Status: status}
	switch {
	case status == http.StatusOK:
		return r
	case status == http.StatusGone, reason == apns2.ReasonBadDeviceToken, reason == apns2.ReasonDeviceTokenNotForTopic,
		reason == apns2.ReasonUnregistered:
		r.Invalid = true
	case status == http.StatusTooManyRequests || status >= 500:
		r.Retry = true
	}
	r.Err = fmt.Errorf("APNs answered %d %s", status, reason)
	return r
}

// fcmSender sends through the FCM HTTP v1 API.
type fcmSender struct {
	tokens  oauth2.TokenSource
	client  *http.Client
	base    string
	project string
}

type fcmError struct {
	Error struct {
		Code    int    `json:"code"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Details []struct {
			Type      string `json:"@type"`
			ErrorCode string `json:"errorCode"`
		} `json:"details"`
	} `json:"error"`
}

func (s *fcmSender) post(ctx context.Context, msg map[string]any, validateOnly bool) PushResult {
	tok, err := s.tokens.Token()
	if err != nil {
		return PushResult{Err: fmt.Errorf("the FCM token endpoint refused the service account: %w", err)}
	}
	body, err := json.Marshal(map[string]any{"message": msg, "validate_only": validateOnly})
	if err != nil {
		return PushResult{Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"/v1/projects/"+s.project+"/messages:send", bytes.NewReader(body))
	if err != nil {
		return PushResult{Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	tok.SetAuthHeader(req)
	res, err := s.client.Do(req)
	if err != nil {
		return PushResult{Retry: true, Err: err}
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	r := PushResult{Status: res.StatusCode}
	if res.StatusCode == http.StatusOK {
		return r
	}
	var e fcmError
	_ = json.Unmarshal(raw, &e)
	code := e.Error.Status
	for _, d := range e.Error.Details {
		if d.ErrorCode != "" {
			code = d.ErrorCode
		}
	}
	switch {
	case code == "UNREGISTERED" || res.StatusCode == http.StatusNotFound:
		r.Invalid = true
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500 || code == "QUOTA_EXCEEDED" || code == "UNAVAILABLE":
		r.Retry = true
	}
	r.Err = fmt.Errorf("FCM answered %d %s", res.StatusCode, code)
	return r
}

func (s *fcmSender) Send(ctx context.Context, d users.Device, m PushMessage) PushResult {
	msg := map[string]any{"token": d.Token}
	if len(m.Data) > 0 {
		msg["data"] = m.Data
	}
	badge := m.Badge
	android := map[string]any{"priority": "high"}
	if m.Title != "" || m.Body != "" {
		msg["notification"] = map[string]string{"title": m.Title, "body": m.Body}
		android["notification"] = map[string]any{"notification_count": badge}
	}
	if m.CollapseID != "" {
		android["collapse_key"] = m.CollapseID
	}
	msg["android"] = android
	msg["apns"] = map[string]any{"payload": map[string]any{"aps": map[string]any{"badge": badge}}}
	return s.post(ctx, msg, false)
}

// check proves the service account: a token and a validate-only send to a topic.
func (s *fcmSender) check(ctx context.Context) PushResult {
	return s.post(ctx, map[string]any{"topic": "parley-test", "notification": map[string]string{"title": "Parley test"}}, true)
}

// webpushSender sends Web Push messages with VAPID (RFC 8291, RFC 8292).
type webpushSender struct {
	client  *http.Client
	subject string
	public  string
	private string
}

func (s *webpushSender) Send(ctx context.Context, d users.Device, m PushMessage) PushResult {
	var sub webpush.Subscription
	if err := json.Unmarshal([]byte(d.Token), &sub); err != nil {
		return PushResult{Invalid: true, Err: fmt.Errorf("the subscription does not parse: %w", err)}
	}
	body, err := json.Marshal(map[string]any{"title": m.Title, "body": m.Body, "badge": m.Badge, "data": m.Data})
	if err != nil {
		return PushResult{Err: err}
	}
	opts := &webpush.Options{HTTPClient: s.client, Subscriber: s.subject, VAPIDPublicKey: s.public, VAPIDPrivateKey: s.private,
		TTL: 24 * 3600, Urgency: webpush.UrgencyHigh, Topic: m.CollapseID}
	res, err := webpush.SendNotificationWithContext(ctx, body, &sub, opts)
	if err != nil {
		return PushResult{Retry: true, Err: err}
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	r := PushResult{Status: res.StatusCode}
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return r
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		r.Invalid = true
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
		r.Retry = true
	}
	r.Err = errors.New("the push service answered " + strconv.Itoa(res.StatusCode))
	return r
}

// pushTimeout bounds one provider call: shorter than the QueueBox destination timeout (§12.1).
const pushTimeout = 10 * time.Second
