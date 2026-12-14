// Package parley is the Parley server SDK for Go: the REST API (generated from the OpenAPI document), user and
// server token creation, webhook signature checks and typed webhook events.
//
//	c, err := parley.NewServerClient("https://chat.example.com", apiKey, secret)
//	res, err := c.UpsertUsersWithResponse(ctx, parley.UpsertUsersJSONRequestBody{Users: []parley.UserInput{{Id: "ana"}}})
package parley

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.1 -config oapi-codegen.yaml ../../api/openapi-3.0.json

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signJWT(secret []byte, claims map[string]any) (string, error) {
	head := b64([]byte(`{"alg":"HS256","typ":"JWT"}`))
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	body := b64(raw)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(head + "." + body))
	return head + "." + body + "." + b64(mac.Sum(nil)), nil
}

// CreateUserToken makes a user token for one user, signed with an app secret. A ttl of 0 makes a token without
// expiry, which an app that requires expiry refuses.
func CreateUserToken(secret, userID string, ttl time.Duration) (string, error) {
	if userID == "" {
		return "", errors.New("parley: the user ID is empty")
	}
	now := time.Now().Unix()
	claims := map[string]any{"user_id": userID, "iat": now}
	if ttl > 0 {
		claims["exp"] = now + int64(ttl/time.Second)
	}
	return signJWT([]byte(secret), claims)
}

// CreateServerToken makes a server token, signed with an app secret. It acts for the customer's backend.
func CreateServerToken(secret string) (string, error) {
	return signJWT([]byte(secret), map[string]any{"server": true, "iat": time.Now().Unix()})
}

// NewServerClient returns an API client that sends the app's API key and a fresh server token on every request.
func NewServerClient(baseURL, apiKey, secret string, opts ...ClientOption) (*ClientWithResponses, error) {
	auth := WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
		tok, err := CreateServerToken(secret)
		if err != nil {
			return err
		}
		req.Header.Set("Parley-Api-Key", apiKey)
		req.Header.Set("Authorization", "Bearer "+tok)
		return nil
	})
	return NewClientWithResponses(strings.TrimRight(baseURL, "/"), append([]ClientOption{auth}, opts...)...)
}

// ErrSignature is the error of VerifyWebhook.
var ErrSignature = errors.New("parley: the webhook signature is not valid")

// DefaultTolerance is the largest age of a webhook request that VerifyWebhook accepts.
const DefaultTolerance = 5 * time.Minute

// VerifyWebhook checks X-Parley-Signature and X-Parley-Timestamp against the raw body and returns the typed
// event. Pass the body exactly as received.
func VerifyWebhook(secret string, body []byte, signature, timestamp string, tolerance time.Duration) (*WebhookPayload, error) {
	if tolerance == 0 {
		tolerance = DefaultTolerance
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: X-Parley-Timestamp is missing", ErrSignature)
	}
	if d := time.Since(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return nil, fmt.Errorf("%w: the timestamp is outside the tolerance", ErrSignature)
	}
	got, ok := strings.CutPrefix(strings.TrimSpace(signature), "v1=")
	sig, err := hex.DecodeString(got)
	if !ok || err != nil {
		return nil, fmt.Errorf("%w: X-Parley-Signature is missing or not v1", ErrSignature)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "."))
	mac.Write(body)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, fmt.Errorf("%w: it does not match the body", ErrSignature)
	}
	var p WebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("parley: the webhook body is not an event: %w", err)
	}
	return &p, nil
}

// VerifyWebhookRequest reads the headers of a webhook request; body is the raw body that the handler read.
func VerifyWebhookRequest(secret string, r *http.Request, body []byte) (*WebhookPayload, error) {
	return VerifyWebhook(secret, body, r.Header.Get("X-Parley-Signature"), r.Header.Get("X-Parley-Timestamp"), 0)
}
