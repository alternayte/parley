package main

import (
	"bytes"
	"context"
	"io"
	"net/http"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/mcp"
)

// mcpCmd serves the MCP tools over stdio with the CLI login (§15.5).
func mcpCmd(ctx context.Context, args []string) error {
	o, err := parseOpts(args)
	if err != nil {
		return err
	}
	r, err := openRemote(o)
	if err != nil {
		return err
	}
	t := &mcp.Tools{Version: app.Version, Do: func(ctx context.Context, method, path, appKey string, body []byte) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, r.ctx.URL+path, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+r.ctx.Token)
		req.Header.Set("User-Agent", "parley-mcp/"+app.Version)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if appKey != "" {
			req.Header.Set("Parley-Api-Key", appKey)
		}
		res, err := r.http.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = res.Body.Close() }()
		out, err := io.ReadAll(res.Body)
		return res.StatusCode, out, err
	}}
	return t.Server().Run(ctx, &sdk.StdioTransport{})
}
