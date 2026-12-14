package app_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/realtime"
)

// TestSCN_INT_005_EveryRouteAndEventHasASchema checks the generated document; just gen-check checks that it
// matches the code.
func TestSCN_INT_005_EveryRouteAndEventHasASchema(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(repoRoot(), "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	type media struct {
		Schema map[string]any `json:"schema"`
	}
	type op struct {
		OperationID string `json:"operationId"`
		RequestBody *struct {
			Content map[string]media `json:"content"`
		} `json:"requestBody"`
		Responses map[string]struct {
			Content map[string]media `json:"content"`
		} `json:"responses"`
	}
	var doc struct {
		Paths      map[string]map[string]op `json:"paths"`
		Webhooks   map[string]map[string]op `json:"webhooks"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	// Routes of the sign-in library (auth-all) document errors only in their own reference.
	authAll := func(path string) bool { return strings.HasPrefix(path, "/auth/") }
	for path, ops := range doc.Paths {
		for method, o := range ops {
			if o.RequestBody != nil {
				for ct, m := range o.RequestBody.Content {
					if len(m.Schema) == 0 {
						t.Errorf("%s %s (%s): the %s request body has no schema", method, path, o.OperationID, ct)
					}
				}
			}
			ok := false
			for status, r := range o.Responses {
				if !strings.HasPrefix(status, "2") && status != "101" && status != "302" && status != "303" {
					continue
				}
				ok = true
				for ct, m := range r.Content {
					if len(m.Schema) == 0 {
						t.Errorf("%s %s (%s): the %s %s answer has no schema", method, path, o.OperationID, status, ct)
					}
				}
			}
			if !ok && !authAll(path) {
				t.Errorf("%s %s (%s) documents no success answer", method, path, o.OperationID)
			}
		}
	}
	enum := func(schema string) []string {
		s, ok := doc.Components.Schemas[schema]
		if !ok {
			t.Fatalf("no schema %s", schema)
		}
		return s.Properties["type"].Enum
	}
	socket := enum("Event")
	for _, frame := range []string{"ConnectionOK", "SeqSkip", "HealthCheck", "TokenExpiring", "ResyncRequired"} {
		socket = append(socket, enum(frame)...)
	}
	for _, k := range events.Kinds {
		if !k.BackendOnly() && !slices.Contains(socket, string(k)) {
			t.Errorf("the socket frames have no schema for %s", k)
		}
		for _, payload := range []string{"WebhookPayload", "BridgePayload"} {
			if !slices.Contains(enum(payload), string(k)) {
				t.Errorf("%s has no type %s", payload, k)
			}
		}
	}
	for _, typ := range []string{realtime.TypingStart, realtime.TypingStop, "connection.ok", "seq.skip", "health.check", "token.expiring", "resync.required"} {
		if !slices.Contains(socket, typ) {
			t.Errorf("the socket frames have no schema for %s", typ)
		}
	}
	for _, name := range []string{"event", "beforeSend", "bridge"} {
		if _, ok := doc.Webhooks[name]; !ok {
			t.Errorf("the document has no webhook %s", name)
		}
	}
	// Every component schema is also served at /v1/schemas/<name>.json and written to api/schemas.
	for name := range doc.Components.Schemas {
		if _, err := os.Stat(filepath.Join(repoRoot(), "api", "schemas", name+".json")); err != nil {
			t.Errorf("api/schemas has no %s.json", name)
		}
	}
	for _, name := range []string{"IngestCommand", "IngestMessage", "HookAnswer"} {
		if _, err := os.Stat(filepath.Join(repoRoot(), "api", "schemas", name+".json")); err != nil {
			t.Errorf("api/schemas has no %s.json", name)
		}
	}
}
