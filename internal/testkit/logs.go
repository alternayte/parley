package testkit

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// The log capture of one test process (SCN-CORE-010). Every log line of every test in the package goes here,
// and Main fails the package when a registered secret appears in it.
var capture = struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	secrets map[string]string // value -> kind
}{secrets: map[string]string{}}

type captureWriter struct{}

func (captureWriter) Write(p []byte) (int, error) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return capture.buf.Write(p)
}

// Logger returns a logger that writes to the capture, and also to standard error when PARLEY_TEST_VERBOSE is set.
func Logger() *slog.Logger { return LoggerTo(nil) }

// LoggerTo is Logger that also writes to extra, when it is not nil.
func LoggerTo(extra io.Writer) *slog.Logger {
	var w io.Writer = captureWriter{}
	if extra != nil {
		w = io.MultiWriter(w, extra)
	}
	if os.Getenv("PARLEY_TEST_VERBOSE") != "" {
		w = io.MultiWriter(w, os.Stderr)
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// Secret registers a secret value that must never appear in a log line.
func Secret(kind, value string) {
	if len(value) < 8 {
		return
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.secrets[value] = kind
}

// SecretBytes registers a binary secret in the encodings that code could log.
func SecretBytes(kind string, value []byte) {
	Secret(kind, string(value))
	Secret(kind+" (base64)", base64.StdEncoding.EncodeToString(value))
	Secret(kind+" (base64url)", base64.RawURLEncoding.EncodeToString(value))
	Secret(kind+" (hex)", fmt.Sprintf("%x", value))
}

// Captured reports whether the capture holds s.
func Captured(s string) bool {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return bytes.Contains(capture.buf.Bytes(), []byte(s))
}

func leaks() []string {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	kinds := map[string]bool{}
	for v, kind := range capture.secrets {
		if bytes.Contains(capture.buf.Bytes(), []byte(v)) {
			kinds[kind] = true
		}
	}
	out := make([]string, 0, len(kinds))
	for k := range kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Main runs the tests of a package with the capture as the default logger, then fails the package when a
// registered secret appears in any captured line. With PARLEY_TEST_LOG_DIR set, it also writes the capture there.
// Use it from TestMain: func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }.
func Main(m *testing.M) int {
	slog.SetDefault(Logger())
	code := m.Run()
	if dir := os.Getenv("PARLEY_TEST_LOG_DIR"); dir != "" {
		name := strings.ReplaceAll(filepath.Base(os.Args[0]), string(filepath.Separator), "_") + ".log"
		capture.mu.Lock()
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, name), capture.buf.Bytes(), 0o644)
		capture.mu.Unlock()
	}
	if l := leaks(); len(l) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: the log capture of this package holds secrets of these kinds: %s (SCN-CORE-010)\n", strings.Join(l, ", "))
		return 1
	}
	return code
}
