package app

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/alternayte/parley/internal/app/ui"
)

// dashboardHandler serves the dashboard SPA: files when they exist, else index.html for client routes.
func (s *Server) dashboardHandler() http.Handler {
	var root fs.FS
	if s.Config.DashboardDir != "" {
		root = os.DirFS(s.Config.DashboardDir)
	} else {
		sub, err := fs.Sub(ui.Dist, "dist")
		if err != nil {
			panic(err)
		}
		root = sub
	}
	files := http.FileServerFS(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSONProblem(w, NewProblem("method_not_allowed", "this path serves the dashboard", ""))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/internal/") {
			writeJSONProblem(w, NewProblem("not_found", "no route for "+r.URL.Path, ""))
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" {
			if st, err := fs.Stat(root, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		index, err := fs.ReadFile(root, "index.html")
		if err != nil {
			writeJSONProblem(w, NewProblem("unavailable", "the dashboard is not built into this binary: run just web, then build again", ""))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; connect-src 'self' ws: wss:; frame-ancestors 'none'")
		_, _ = w.Write(index)
	})
}

func writeJSONProblem(w http.ResponseWriter, p *Problem) {
	for k, v := range p.GetHeaders() {
		w.Header()[k] = v
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}
