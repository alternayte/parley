package app_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// exportFiles asks for an export with POST path, waits for the job, downloads the ZIP through its signed link and
// returns its files by name.
func exportFiles(t *testing.T, c *client, path string, body any) (string, map[string][]byte) {
	t.Helper()
	method := "POST"
	if body == nil {
		method = "GET"
	}
	job := c.must(http.StatusOK, method, path, body).JSON(t)
	id := job["id"].(string)
	deadline := time.Now().Add(20 * time.Second)
	for job["status"] == "pending" {
		if time.Now().After(deadline) {
			t.Fatalf("export %s is still pending", id)
		}
		time.Sleep(50 * time.Millisecond)
		job = c.must(http.StatusOK, "GET", "/v1/exports/"+id, nil).JSON(t)
	}
	if job["status"] != "done" {
		t.Fatalf("export %v", job)
	}
	link := job["download"].(string)
	link = link[strings.Index(link, "/v1/exports/"):]
	res, err := http.Get(c.base + link)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("download %s: %d %s", link, res.StatusCode, raw)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name], _ = io.ReadAll(rc)
		rc.Close()
	}
	return id, out
}

// checkSums fails when SHA256SUMS does not match every other file of an export.
func checkSums(t *testing.T, files map[string][]byte) {
	t.Helper()
	sums := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(files["SHA256SUMS"])), "\n") {
		sum, name, _ := strings.Cut(l, "  ")
		sums[name] = sum
	}
	for name, b := range files {
		if name == "SHA256SUMS" {
			continue
		}
		h := sha256.Sum256(b)
		if sums[name] != hex.EncodeToString(h[:]) {
			t.Errorf("SHA256SUMS does not match %s", name)
		}
		delete(sums, name)
	}
	if len(sums) > 0 {
		t.Errorf("SHA256SUMS lists missing files %v", sums)
	}
}
