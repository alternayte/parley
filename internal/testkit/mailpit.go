package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// MailpitImage is the mail catcher of §24.4.
const MailpitImage = "axllent/mailpit:v1.35.1"

// Mailpit is a running Mailpit container: SMTP without TLS or auth, and its HTTP API.
type Mailpit struct {
	C        testcontainers.Container
	SMTPHost string
	SMTPPort int
	API      string
}

// StartMailpit runs Mailpit for one test.
func StartMailpit(t testing.TB) *Mailpit {
	t.Helper()
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        MailpitImage,
			Env:          map[string]string{"MP_SMTP_AUTH_ACCEPT_ANY": "true", "MP_SMTP_AUTH_ALLOW_INSECURE": "true"},
			ExposedPorts: []string{"1025/tcp", "8025/tcp"},
			WaitingFor:   wait.ForHTTP("/livez").WithPort("8025/tcp").WithStartupTimeout(time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start mailpit: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	smtp, err := c.MappedPort(ctx, "1025/tcp")
	if err != nil {
		t.Fatal(err)
	}
	api, err := c.MappedPort(ctx, "8025/tcp")
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(smtp.Port())
	return &Mailpit{C: c, SMTPHost: host, SMTPPort: port, API: fmt.Sprintf("http://%s:%s", host, api.Port())}
}

// Mail is one message that Mailpit holds.
type Mail struct {
	ID      string
	To      []string
	Subject string
	Created time.Time
	HTML    string
	Text    string
	Headers map[string][]string
}

func (m *Mailpit) get(t testing.TB, path string, out any) {
	t.Helper()
	res, err := http.Get(m.API + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("mailpit %s: %d", path, res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		t.Fatalf("mailpit %s: %v", path, err)
	}
}

// Messages returns every message with its parts and headers, oldest first. With to set, only messages to it.
func (m *Mailpit) Messages(t testing.TB, to string) []Mail {
	t.Helper()
	var list struct {
		Messages []struct {
			ID      string `json:"ID"`
			Created time.Time
			Subject string
			To      []struct{ Address string }
		} `json:"messages"`
	}
	path := "/api/v1/messages?limit=1000"
	if to != "" {
		path = "/api/v1/search?limit=1000&query=" + url.QueryEscape("to:"+to)
	}
	m.get(t, path, &list)
	out := make([]Mail, 0, len(list.Messages))
	for i := len(list.Messages) - 1; i >= 0; i-- {
		l := list.Messages[i]
		mail := Mail{ID: l.ID, Subject: l.Subject, Created: l.Created}
		for _, a := range l.To {
			mail.To = append(mail.To, a.Address)
		}
		var body struct{ HTML, Text string }
		m.get(t, "/api/v1/message/"+l.ID, &body)
		mail.HTML, mail.Text = body.HTML, body.Text
		m.get(t, "/api/v1/message/"+l.ID+"/headers", &mail.Headers)
		out = append(out, mail)
	}
	return out
}

// Raw returns the source of one message.
func (m *Mailpit) Raw(t testing.TB, id string) string {
	t.Helper()
	res, err := http.Get(m.API + "/api/v1/message/" + id + "/raw")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
