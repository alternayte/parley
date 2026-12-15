package testkit

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/alternayte/parley/internal/db/dbtest"
)

// QueueBox is a running QueueBox container (§24.4) on a test database.
type QueueBox struct {
	C          testcontainers.Container
	AdminURL   string // management port: /health, /admin
	InboxURL   string // the HTTP inbox port
	AdminToken string
	IngestTok  string
}

// HostURL is how a container reaches a server of the test process.
func HostURL(port int) string { return fmt.Sprintf("http://host.docker.internal:%d", port) }

// ListenAll starts an httptest server on every interface, so a container reaches it through host.docker.internal.
func ListenAll(t testing.TB, h http.Handler) (*httptest.Server, int) {
	t.Helper()
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	_ = srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, l.Addr().(*net.TCPAddr).Port
}

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

// StartQueueBox runs QueueBox with deploy/queuebox.yml on the test database. The parley-deliver destination points
// at deliverURL. extra is YAML that the test appends (more destinations and routes go in a second file that
// replaces the routes block: pass the whole routes list there when you add routes).
func StartQueueBox(t testing.TB, d *dbtest.Database, deliverURL, deliverToken string, edit func(yaml string) string) *QueueBox {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(), "deploy", "queuebox.yml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.ReplaceAll(string(raw), "http://parley:8081", deliverURL)
	if edit != nil {
		cfg = edit(cfg)
	}
	q := &QueueBox{AdminToken: "qb-admin-test-token", IngestTok: "qb-ingest-test-token"}
	Secret("queuebox admin token", q.AdminToken)
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: dbtest.QueueBoxImage,
			Env: map[string]string{
				"QUEUEBOX_CONFIG_FILE":       "/etc/queuebox/queuebox.yml",
				"QUEUEBOX_DATABASE_URL":      fmt.Sprintf("jdbc:postgresql://host.docker.internal:%s/%s?currentSchema=queuebox", d.HostPort(t), d.Name),
				"QUEUEBOX_DATABASE_USERNAME": "queuebox",
				"QUEUEBOX_DATABASE_PASSWORD": dbtest.Password,
				"QB_ADMIN_TOKEN":             q.AdminToken,
				"PARLEY_DELIVER_TOKEN":       deliverToken,
				"PARLEY_INGEST_TOKEN":        q.IngestTok,
			},
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(cfg), ContainerFilePath: "/etc/queuebox/queuebox.yml", FileMode: 0o644}},
			ExposedPorts: []string{"8080/tcp", "9090/tcp"},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.ExtraHosts = append(hc.ExtraHosts, "host.docker.internal:host-gateway")
			},
			WaitingFor: wait.ForHTTP("/health/ready").WithPort("9090/tcp").WithStartupTimeout(3 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		// The causes in QueueBox's own log say why it is not ready, for example that it cannot reach PostgreSQL.
		if c != nil {
			if logs, lerr := c.Logs(context.Background()); lerr == nil {
				raw, _ := io.ReadAll(io.LimitReader(logs, 1<<20))
				var causes []string
				for _, line := range strings.Split(string(raw), "\n") {
					if (strings.Contains(line, "Caused by") || strings.Contains(line, "ERROR") || strings.Contains(line, "FATAL")) &&
						!slices.Contains(causes, line) && len(causes) < 10 {
						causes = append(causes, line)
					}
				}
				t.Logf("queuebox did not start; its errors:\n%s", strings.Join(causes, "\n"))
			}
			_ = c.Terminate(context.Background())
		}
		t.Fatalf("start queuebox: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			if logs, err := c.Logs(context.Background()); err == nil {
				b := make([]byte, 8000)
				n, _ := logs.Read(b)
				t.Logf("queuebox logs: %s", b[:n])
			}
		}
		_ = c.Terminate(context.Background())
	})
	q.C = c
	q.refresh(t)
	return q
}

func (q *QueueBox) refresh(t testing.TB) {
	t.Helper()
	ctx := context.Background()
	host, err := q.C.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := q.C.MappedPort(ctx, "9090/tcp")
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := q.C.MappedPort(ctx, "8080/tcp")
	if err != nil {
		t.Fatal(err)
	}
	q.AdminURL = fmt.Sprintf("http://%s:%s", host, admin.Port())
	q.InboxURL = fmt.Sprintf("http://%s:%s", host, inbox.Port())
}

// Stop stops the container; Start starts it again and waits until it is ready.
func (q *QueueBox) Stop(t testing.TB) {
	t.Helper()
	timeout := 30 * time.Second
	if err := q.C.Stop(context.Background(), &timeout); err != nil {
		t.Fatal(err)
	}
}

// Start starts a stopped container and waits until it is ready.
func (q *QueueBox) Start(t testing.TB) {
	t.Helper()
	if err := q.C.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	q.refresh(t)
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		res, err := http.Get(q.AdminURL + "/health/ready")
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatal("queuebox did not become ready after a restart")
}
