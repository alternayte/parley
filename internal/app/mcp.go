package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/go-chi/chi/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alternayte/parley/internal/mcp"
)

// mcpHandler serves the MCP tools over Streamable HTTP (§15.5). The caller authenticates with an access token; each
// tool call runs through the API router with that token, so scopes, rules and the audit log apply.
func (s *Server) mcpHandler() http.Handler {
	h := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		auth := r.Header.Get("Authorization")
		t := &mcp.Tools{Version: Version, Do: func(ctx context.Context, method, path, appKey string, body []byte) (int, []byte, error) {
			// A fresh route context: chi reuses one it finds in the context, which would keep the /mcp route.
			ctx = context.WithValue(ctx, chi.RouteCtxKey, nil)
			req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
			req.Header.Set("Authorization", auth)
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if appKey != "" {
				req.Header.Set("Parley-Api-Key", appKey)
			}
			rec := httptest.NewRecorder()
			s.router.ServeHTTP(rec, req)
			out, err := io.ReadAll(rec.Result().Body)
			return rec.Code, out, err
		}}
		return t.Server()
	}, &sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := CallerFrom(r.Context()); c.Kind != KindToken {
			w.Header().Set("WWW-Authenticate", `Bearer realm="parley", error="invalid_token"`)
			writeJSONProblem(w, NewProblem("unauthenticated", "the MCP server needs an access token (pk_...) as a bearer token", ""))
			return
		}
		h.ServeHTTP(w, r)
	})
}
