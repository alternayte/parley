package app_test

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

// squidImage is the forward proxy of SCN-CORE-005 (§24.4), pinned by digest.
const squidImage = "ubuntu/squid@sha256:6a097f68bae708cedbabd6188d68c7e2e7a38cedd05a176e1cc0ba29e3bbe029"

const squidConf = `http_port 3128
http_access allow all
access_log /var/log/squid/access.log squid
cache deny all
pid_filename none
`

func TestSCN_CORE_005_ProxyAndExtraCA(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trusted, trustedPort, caPEM, err := receiver.NewTLSOnAll("receiver.test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(trusted.Close)
	untrusted, untrustedPort, _, err := receiver.NewTLSOnAll("other.test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(untrusted.Close)
	caFile := filepath.Join(t.TempDir(), "extra-ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	proxy, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        squidImage,
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(squidConf), ContainerFilePath: "/etc/squid/squid.conf", FileMode: 0o644}},
			ExposedPorts: []string{"3128/tcp"},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.ExtraHosts = append(hc.ExtraHosts, "receiver.test:host-gateway", "other.test:host-gateway")
			},
			WaitingFor: wait.ForListeningPort("3128/tcp").WithStartupTimeout(time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Terminate(context.Background()) })
	proxyPort, err := proxy.MappedPort(ctx, "3128/tcp")
	if err != nil {
		t.Fatal(err)
	}
	proxyURL := "http://127.0.0.1:" + proxyPort.Port()

	f := testkit.NewFixture(t)
	testkit.Secret("deliver token", testDeliverToken)
	n := startNodeConfig(t, f.Env, "all", func(c *app.Config) {
		c.HTTPSProxy, c.ExtraCAFile = proxyURL, caFile
	}, func(s *app.Server) {
		s.Deliverer.Token = testDeliverToken
		s.Deliverer.Guard.AllowPrivate = true // the receivers listen on this host
		s.Deliverer.Guard.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil // the check before the proxy; the proxy resolves again
		}
		s.Deliverer.Schedule = []time.Duration{time.Second}
	})
	_, port := testkit.ListenAll(t, n.S.Deliverer)
	testkit.StartQueueBox(t, f.DBT, testkit.HostURL(port), testDeliverToken, nil)

	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "px", "members": members("ana", "ben")})
	createHook(t, srv, "https://receiver.test:"+strconv.Itoa(trustedPort)+"/ok", map[string]any{"events": []string{"message.new"}})
	bad := createHook(t, srv, "https://other.test:"+strconv.Itoa(untrustedPort)+"/bad", map[string]any{"events": []string{"message.new"}})
	n.user(t, f.Acme, testkit.ID("ana")).must(http.StatusOK, "POST", "/v1/channels/messaging/px/messages", map[string]any{"text": "through the proxy"})

	t.Run("a webhook to a receiver of the extra CA passes through the proxy", func(t *testing.T) {
		if _, got := trusted.Wait("/ok", 30*time.Second, func(r []receiver.Request) bool { return len(r) >= 1 }); !got {
			t.Fatal("no webhook call through the proxy within 30 s")
		}
		// Squid logs a tunnel when it closes: after the idle timeout of the guard's client (30 s).
		want := "CONNECT receiver.test:" + strconv.Itoa(trustedPort)
		deadline := time.Now().Add(60 * time.Second)
		for {
			_, logs, err := proxy.Exec(ctx, []string{"cat", "/var/log/squid/access.log"})
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(logs)
			if strings.Contains(string(b), want) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the proxy log has no %s:\n%s", want, b)
			}
			time.Sleep(time.Second)
		}
	})

	t.Run("a receiver whose CA is not trusted fails with a TLS error in the deliveries log", func(t *testing.T) {
		deadline := time.Now().Add(30 * time.Second)
		for {
			var log struct {
				Deliveries []struct {
					Status string `json:"status"`
					Error  string `json:"error"`
				} `json:"deliveries"`
			}
			srv.must(http.StatusOK, "GET", "/v1/webhooks/"+bad.ID+"/deliveries", nil).Decode(t, &log)
			if len(log.Deliveries) > 0 {
				d := log.Deliveries[0]
				if d.Status == "delivered" || !strings.Contains(d.Error, "TLS failed") {
					t.Fatalf("delivery to the untrusted receiver: %+v", d)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no delivery attempt to the untrusted receiver within 30 s")
			}
			time.Sleep(500 * time.Millisecond)
		}
		if got := untrusted.Requests("/bad"); len(got) != 0 {
			t.Fatalf("the untrusted receiver got %d requests", len(got))
		}
	})
}
