package app

import (
	"net/http/httptest"
	"testing"
)

// A client cannot choose its rate-limit bucket with X-Forwarded-For: only entries that trusted proxies appended count.
func TestClientIPIgnoresSpoofedForwardedFor(t *testing.T) {
	t.Parallel()
	proxies, err := parseProxies("10.0.0.0/8, 192.0.2.7")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ peer, xff, want string }{
		{"203.0.113.5:4000", "198.51.100.1", "203.0.113.5"},           // not from a proxy: the header is ignored
		{"10.1.2.3:4000", "198.51.100.1, 203.0.113.9", "203.0.113.9"}, // the client put 198.51.100.1 first
		{"10.1.2.3:4000", "203.0.113.9, 192.0.2.7", "203.0.113.9"},    // two proxies
		{"10.1.2.3:4000", "", "10.1.2.3"},                             // no header
		{"10.1.2.3:4000", "garbage, 203.0.113.9", "203.0.113.9"},      // the client's garbage is left of the real hop
		{"10.1.2.3:4000", "203.0.113.9, garbage", "10.1.2.3"},         // a proxy wrote garbage: use the peer
		{"[::ffff:10.1.2.3]:4000", "203.0.113.9", "203.0.113.9"},      // a mapped address of a proxy
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := clientIP(r, proxies); got != c.want {
			t.Errorf("peer %s, X-Forwarded-For %q: got %s, want %s", c.peer, c.xff, got, c.want)
		}
	}
}
