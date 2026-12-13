package apps

// Limits are the per-app limits of Appendix B.1.
type Limits struct {
	SendsPer10s          int `json:"sends_per_10s"`
	ClientRequestsPer10s int `json:"client_requests_per_10s"`
	ReactionsPer10s      int `json:"reactions_per_10s"`
	UploadsPerMinute     int `json:"uploads_per_minute"`
	ServerRequestsPerS   int `json:"server_requests_per_s"`
	SocketsPerUser       int `json:"sockets_per_user"`
	FrameBytes           int `json:"frame_bytes"`
	FramesPerSecond      int `json:"frames_per_second"`
	WebhooksPerApp       int `json:"webhooks_per_app"`
	DevicesPerUser       int `json:"devices_per_user"`
}

// JWKS holds the JWKS token mode of an app (§6.2).
type JWKS struct {
	Enabled     bool   `json:"enabled"`
	URL         string `json:"url,omitempty"`
	Issuer      string `json:"issuer,omitempty"`
	Audience    string `json:"audience,omitempty"`
	UserIDClaim string `json:"user_id_claim,omitempty"`
}

// Settings are the versioned settings of an app (§6.1).
type Settings struct {
	RequireTokenExpiry    bool     `json:"require_token_expiry"`
	MaxUserTokenTTLSec    int      `json:"max_user_token_ttl_s"`
	AllowedOrigins        []string `json:"allowed_origins"`
	OnUserDelete          string   `json:"on_user_delete"`          // hard_delete | anonymize
	PushMode              string   `json:"push_mode"`               // builtin | delegate | off
	EmailMode             string   `json:"email_mode"`              // builtin | delegate | off
	ClientChannelCreation string   `json:"client_channel_creation"` // any | contacts | off
	JWKS                  JWKS     `json:"jwks"`
	Limits                Limits   `json:"limits"`
}

// DefaultSettings are the settings of a new app.
func DefaultSettings() Settings {
	return Settings{
		RequireTokenExpiry:    true,
		MaxUserTokenTTLSec:    30 * 24 * 3600,
		AllowedOrigins:        []string{},
		OnUserDelete:          "hard_delete",
		PushMode:              "builtin",
		EmailMode:             "builtin",
		ClientChannelCreation: "any",
		Limits: Limits{
			SendsPer10s:          20,
			ClientRequestsPer10s: 100,
			ReactionsPer10s:      20,
			UploadsPerMinute:     10,
			ServerRequestsPerS:   1000,
			SocketsPerUser:       10,
			FrameBytes:           64 * 1024,
			FramesPerSecond:      20,
			WebhooksPerApp:       10,
			DevicesPerUser:       25,
		},
	}
}
