package outbound

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
)

// Sign returns the X-Parley-Signature value of webhooks and hooks: v1= and the hex HMAC-SHA256 of
// timestamp + "." + body (§12.1).
func Sign(secret []byte, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

// CheckURL checks the form of a URL that Parley calls: http or https, a host, no user info, at most 2,000
// characters. The guard checks the address when Parley connects (SI-12).
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("url must be an absolute http or https URL")
	}
	if u.User != nil {
		return fmt.Errorf("url must not hold a user name or password")
	}
	if len(raw) > 2000 {
		return fmt.Errorf("url holds at most 2,000 characters")
	}
	return nil
}
