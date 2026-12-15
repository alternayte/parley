package app

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Config is the environment configuration of a node (Appendix A).
type Config struct {
	DatabaseURL        string
	OwnerDatabaseURL   string
	MasterKey          string
	MasterKeyFile      string
	PublicURL          string
	Role               string
	HTTPPort           int
	InternalPort       int
	DeliverToken       string
	QueueBoxURL        string
	QueueBoxAdminToken string
	Storage            string
	S3Endpoint         string
	AllowPrivateNets   bool
	TrustedProxies     []netip.Prefix // peers whose X-Forwarded-For entries count for the client address
	BootstrapEmail     string
	OTLPEndpoint       string
	Telemetry          string
	DispatchPartitions int
	AnchorKey          string
	AnchorKeyFile      string
	DashboardDir       string // serve the SPA from disk instead of the embedded build (development)
	HTTPProxy          string // HTTP_PROXY: outbound proxy for http URLs (C-07)
	HTTPSProxy         string // HTTPS_PROXY: outbound proxy for https URLs
	NoProxy            string // NO_PROXY: hosts that skip the proxy
	ExtraCAFile        string // PARLEY_EXTRA_CA_FILE: PEM certificates that outbound TLS trusts with the system roots
	APNsURL            string // PARLEY_APNS_URL: replaces the APNs hosts (a test APNs); empty uses Apple's hosts
	FCMURL             string // PARLEY_FCM_URL: replaces https://fcm.googleapis.com (a test FCM)
	FCMTokenURL        string // PARLEY_FCM_TOKEN_URL: replaces https://oauth2.googleapis.com/token
}

// envAny returns the first set variable of keys.
func envAny(keys ...string) string {
	for _, k := range keys {
		if v := env(k, ""); v != "" {
			return v
		}
	}
	return ""
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) (int, error) {
	v := env(k, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be a number", k)
	}
	return n, nil
}

// LoadConfig reads the environment.
func LoadConfig() (Config, error) {
	c := Config{
		DatabaseURL:        env("PARLEY_DATABASE_URL", ""),
		OwnerDatabaseURL:   env("PARLEY_OWNER_DATABASE_URL", ""),
		MasterKey:          env("PARLEY_MASTER_KEY", ""),
		MasterKeyFile:      env("PARLEY_MASTER_KEY_FILE", ""),
		PublicURL:          strings.TrimRight(env("PARLEY_PUBLIC_URL", "http://localhost:8080"), "/"),
		Role:               env("PARLEY_ROLE", "all"),
		DeliverToken:       env("PARLEY_DELIVER_TOKEN", ""),
		QueueBoxURL:        strings.TrimRight(env("PARLEY_QUEUEBOX_URL", ""), "/"),
		QueueBoxAdminToken: env("PARLEY_QUEUEBOX_ADMIN_TOKEN", ""),
		Storage:            env("PARLEY_STORAGE", "disk:/data"),
		S3Endpoint:         env("PARLEY_S3_ENDPOINT", ""),
		AllowPrivateNets:   env("PARLEY_ALLOW_PRIVATE_NETWORKS", "false") == "true",
		BootstrapEmail:     env("PARLEY_BOOTSTRAP_ADMIN_EMAIL", ""),
		OTLPEndpoint:       env("PARLEY_OTLP_ENDPOINT", ""),
		Telemetry:          env("PARLEY_TELEMETRY", "off"),
		AnchorKey:          env("PARLEY_ANCHOR_KEY", ""),
		AnchorKeyFile:      env("PARLEY_ANCHOR_KEY_FILE", ""),
		DashboardDir:       env("PARLEY_DASHBOARD_DIR", ""),
		HTTPProxy:          envAny("HTTP_PROXY", "http_proxy"),
		HTTPSProxy:         envAny("HTTPS_PROXY", "https_proxy"),
		NoProxy:            envAny("NO_PROXY", "no_proxy"),
		ExtraCAFile:        env("PARLEY_EXTRA_CA_FILE", ""),
		APNsURL:            env("PARLEY_APNS_URL", ""),
		FCMURL:             env("PARLEY_FCM_URL", ""),
		FCMTokenURL:        env("PARLEY_FCM_TOKEN_URL", ""),
	}
	var err error
	if c.TrustedProxies, err = parseProxies(env("PARLEY_TRUSTED_PROXIES", "")); err != nil {
		return c, err
	}
	if c.HTTPPort, err = envInt("PARLEY_HTTP_PORT", 8080); err != nil {
		return c, err
	}
	if c.InternalPort, err = envInt("PARLEY_INTERNAL_PORT", 8081); err != nil {
		return c, err
	}
	if c.DispatchPartitions, err = envInt("PARLEY_DISPATCH_PARTITIONS", 8); err != nil {
		return c, err
	}
	if c.Telemetry != "off" {
		u, err := url.Parse(c.Telemetry)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return c, errors.New("PARLEY_TELEMETRY must be off or the http(s) URL of a telemetry collector")
		}
	}
	switch c.Role {
	case "all", "api", "worker":
	default:
		return c, errors.New("PARLEY_ROLE must be all, api or worker")
	}
	return c, nil
}
