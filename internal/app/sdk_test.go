package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	parley "github.com/alternayte/parley/sdk/go"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

// dotnetImage runs the .NET SDK check, so the host needs no .NET install.
const dotnetImage = "mcr.microsoft.com/dotnet/sdk:10.0@sha256:90e7fd8e883c907d946b623372587fbca8c4f89e10823881f38409610c907fde"

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func TestSCN_INT_006_ServerSDKs(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", func(s *app.Server) { s.Deliverer.Guard.AllowPrivate = true })
	_, port := testkit.ListenAll(t, n.S.Handler())
	rcv := receiver.New()
	t.Cleanup(rcv.Close)
	srv := n.server(t, f.Acme)
	hook := createHook(t, srv, rcv.URL()+"/sdk", map[string]any{})
	srv.must(http.StatusOK, "POST", "/v1/webhooks/"+hook.ID+"/test", nil)
	reqs := rcv.Requests("/sdk")
	if len(reqs) != 1 {
		t.Fatalf("%d test calls", len(reqs))
	}
	call := reqs[0]
	run := fmt.Sprintf("sdk%d", time.Now().UnixNano()%1_000_000)
	env := map[string]string{
		"PARLEY_API_KEY": f.Acme.APIKey, "PARLEY_SECRET": string(f.Acme.Secret), "RUN_ID": run,
		"WEBHOOK_SECRET": hook.Secret, "WEBHOOK_BODY_B64": base64.StdEncoding.EncodeToString(call.Body),
		"WEBHOOK_SIG": call.Header.Get("X-Parley-Signature"), "WEBHOOK_TS": call.Header.Get("X-Parley-Timestamp"),
	}

	t.Run("Go", func(t *testing.T) {
		ctx := context.Background()
		c, err := parley.NewServerClient(n.URL, f.Acme.APIKey, string(f.Acme.Secret))
		if err != nil {
			t.Fatal(err)
		}
		a, b := run+"-go-a", run+"-go-b"
		name := "Go A"
		users, err := c.UpsertUsersWithResponse(ctx, parley.UpsertUsersJSONRequestBody{Users: &[]parley.UserInput{{Id: a, Name: &name}, {Id: b}}})
		if err != nil || users.StatusCode() != http.StatusOK {
			t.Fatalf("upsert users: %v %s", err, users.Body)
		}
		id := run + "-go"
		ch, err := c.CreateChannelWithResponse(ctx, parley.CreateChannelJSONRequestBody{Type: "messaging", Id: &id,
			Members: &[]parley.MemberIn{{UserId: a}, {UserId: b}}})
		if err != nil || ch.StatusCode() != http.StatusOK {
			t.Fatalf("create channel: %v %s", err, ch.Body)
		}
		text := "from the Go SDK"
		msg, err := c.SendMessageWithResponse(ctx, "messaging", id, parley.SendMessageJSONRequestBody{UserId: &a, Text: &text})
		if err != nil || msg.JSON200 == nil || msg.JSON200.Text == nil || *msg.JSON200.Text != text {
			t.Fatalf("send: %v %s", err, msg.Body)
		}
		tok, err := parley.CreateUserToken(string(f.Acme.Secret), a, 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		r := n.as(t, f.Acme, tok).must(http.StatusOK, "GET", "/v1/channels", nil)
		if !strings.Contains(string(r.Body), `"messaging:`+id+`"`) {
			t.Fatalf("the user token does not see its channel: %s", r.Body)
		}
		ev, err := parley.VerifyWebhook(hook.Secret, call.Body, env["WEBHOOK_SIG"], env["WEBHOOK_TS"], 0)
		if err != nil || ev.Type != "webhook.test" {
			t.Fatalf("verify: %v %+v", err, ev)
		}
		changed := append(bytes.TrimRight(call.Body, "}\n"), []byte(" }")...)
		if _, err := parley.VerifyWebhook(hook.Secret, changed, env["WEBHOOK_SIG"], env["WEBHOOK_TS"], 0); err == nil {
			t.Fatal("a changed body passed the signature check")
		}
	})

	t.Run("TypeScript", func(t *testing.T) {
		cmd := exec.Command("bun", "run", "test/int006.ts")
		cmd.Dir = filepath.Join(repoRoot(), "sdk", "server")
		cmd.Env = append(os.Environ(), "PARLEY_URL="+n.URL)
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "ok") {
			t.Fatalf("the TypeScript SDK check failed: %v\n%s", err, out)
		}
	})

	t.Run(".NET", func(t *testing.T) {
		args := []string{"run", "--rm", "--add-host", "host.docker.internal:host-gateway", "-e", "HOME=/tmp", "-e", "DOTNET_CLI_TELEMETRY_OPTOUT=1",
			"-e", "DOTNET_NOLOGO=1", "-e", "PARLEY_URL=" + testkit.HostURL(port), "-u", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
			"-v", filepath.Join(repoRoot(), "sdk", "dotnet") + ":/sdk", "-w", "/sdk"}
		for k, v := range env {
			args = append(args, "-e", k+"="+v)
		}
		args = append(args, dotnetImage, "dotnet", "run", "--project", "test/Int006")
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "ok") {
			t.Fatalf("the .NET SDK check failed: %v\n%s", err, out)
		}
	})
}
