package app_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	tcminio "github.com/testcontainers/testcontainers-go/modules/minio"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/testkit"
)

// minio starts MinIO with a bucket and returns the PARLEY_STORAGE and PARLEY_S3_ENDPOINT values.
func minio(t *testing.T) (storage, endpoint string) {
	t.Helper()
	ctx := context.Background()
	c, err := tcminio.Run(ctx, "cgr.dev/chainguard/minio:latest")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	host, err := c.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", c.Username)
	t.Setenv("AWS_SECRET_ACCESS_KEY", c.Password)
	t.Setenv("AWS_REGION", "us-east-1")
	endpoint = "http://" + host
	st, err := files.Open(ctx, "s3://parley/objects", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.(*files.S3).Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("parley")}); err != nil {
		t.Fatal(err)
	}
	return "s3://parley/objects", endpoint
}

func s3Node(t *testing.T, f *testkit.Fixture, tune func(*app.Server)) *node {
	storage, endpoint := minio(t)
	return startNode(t, f.Env, "all", func(s *app.Server) {
		st, err := files.Open(context.Background(), storage, endpoint)
		if err != nil {
			t.Fatal(err)
		}
		s.Store = st
		if tune != nil {
			tune(s)
		}
	})
}

func (c *client) upload(cid, name string, body []byte) response {
	c.t.Helper()
	typ, id, _ := strings.Cut(cid, ":")
	req, err := http.NewRequest("POST", c.base+"/v1/channels/"+typ+"/"+id+"/uploads?name="+url.QueryEscape(name), bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Parley-Api-Key", c.apiKey)
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return response{Status: res.StatusCode, Header: res.Header, Body: b}
}

// download follows a presigned redirect and returns the final status and body.
func (c *client) download(path string) (int, []byte, string) {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.base+path, nil)
	req.Header.Set("Parley-Api-Key", c.apiKey)
	req.Header.Set("Authorization", "Bearer "+c.token)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noFollow.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusFound {
		loc := res.Header.Get("Location")
		r2, err := http.Get(loc)
		if err != nil {
			c.t.Fatal(err)
		}
		defer r2.Body.Close()
		b, _ := io.ReadAll(r2.Body)
		return r2.StatusCode, b, loc
	}
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, ""
}

func pdfBytes(t *testing.T, size int) []byte {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	copy(b, "%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	return b
}

func zipBytes(t *testing.T) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, _ := w.Create("notes.txt")
	_, _ = f.Write([]byte("hello"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSCN_FILE_001_UploadsOnS3AndDisk(t *testing.T) {
	for _, store := range []string{"s3", "disk"} {
		t.Run(store, func(t *testing.T) {
			f := testkit.NewFixture(t)
			var n *node
			if store == "s3" {
				n = s3Node(t, f, nil)
			} else {
				n = startNode(t, f.Env, "all", nil)
			}
			srv := n.server(t, f.Acme)
			var cfg map[string]any
			srv.must(http.StatusOK, "GET", "/v1/channel-types-defaults", nil).Decode(t, &cfg)
			delete(cfg, "$schema")
			cfg["allowed_mime_types"] = []string{"application/pdf", "image/*"}
			srv.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": "nozip", "config": cfg})
			srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
			srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "nozip", "id": "z1", "members": members("ana")})
			ana := n.user(t, f.Acme, testkit.ID("ana"))
			ben := n.user(t, f.Acme, testkit.ID("ben"))

			pdf := pdfBytes(t, 10<<20)
			sum := sha256.Sum256(pdf)
			var up struct {
				ID     string `json:"id"`
				MIME   string `json:"mime"`
				Size   int64  `json:"size"`
				SHA256 string `json:"sha256"`
				URL    string `json:"url"`
				Name   string `json:"name"`
			}
			r := ana.upload("messaging:t1", "report.pdf", pdf)
			if r.Status != http.StatusOK {
				t.Fatalf("upload: %d %s", r.Status, r.Body)
			}
			r.Decode(t, &up)
			if up.MIME != "application/pdf" || up.Size != 10<<20 || up.SHA256 != hex.EncodeToString(sum[:]) || up.Name != "report.pdf" {
				t.Fatalf("upload answer %+v", up)
			}
			// The owner path: the upload as an attachment, and a member downloads it.
			var msg struct {
				Attachments []struct {
					Type, UploadID, Name, URL string
					Size                      int64
				} `json:"attachments"`
			}
			ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "the report",
				"attachments": []map[string]string{{"upload_id": up.ID}}}).Decode(t, &msg)
			if len(msg.Attachments) != 1 || msg.Attachments[0].Type != "file" || msg.Attachments[0].Name != "report.pdf" || msg.Attachments[0].URL != up.URL {
				t.Fatalf("attachments %+v", msg.Attachments)
			}
			status, body, _ := ben.download(up.URL)
			got := sha256.Sum256(body)
			if status != http.StatusOK || got != sum {
				t.Fatalf("download: status %d, %d bytes, same SHA-256: %v", status, len(body), got == sum)
			}

			r = ana.upload("messaging:t1", "big.pdf", pdfBytes(t, 60<<20))
			checkProblem(t, r, http.StatusRequestEntityTooLarge, "payload_too_large")

			zipped := zipBytes(t)
			r = ana.upload("messaging:t1", "photo.png", zipped)
			r.Decode(t, &up)
			if r.Status != http.StatusOK || up.MIME != "application/zip" {
				t.Fatalf("a .png name with ZIP content: %d, mime %q, want application/zip", r.Status, up.MIME)
			}
			checkProblem(t, ana.upload("nozip:z1", "photo.png", zipped), http.StatusUnsupportedMediaType, "file_type_refused")
		})
	}
}

func TestSCN_FILE_002_DownloadsNeedMembership(t *testing.T) {
	f := testkit.NewFixture(t)
	n := s3Node(t, f, nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	rex := n.user(t, f.Acme, testkit.ID("rex"))
	var up struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	r := ana.upload("messaging:t1", "a.pdf", pdfBytes(t, 4096))
	r.Decode(t, &up)

	checkProblem(t, rex.do("GET", up.URL, nil), http.StatusNotFound, "not_found")

	status, _, link := ana.download(up.URL)
	if status != http.StatusOK || link == "" {
		t.Fatalf("member download on S3: status %d, presigned %q", status, link)
	}
	u, _ := url.Parse(link)
	if u.Query().Get("X-Amz-Expires") != "300" {
		t.Fatalf("presigned URL lives %s s, want 300", u.Query().Get("X-Amz-Expires"))
	}

	// The same URL shape with a 2 s life: MinIO refuses it after the time.
	short := *n.S.Store.(*files.S3)
	short.TTL = 2 * time.Second
	n.S.Store = &short
	_, _, link = ana.download(up.URL)
	time.Sleep(3 * time.Second)
	res, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("an expired presigned URL answered %d, want 403", res.StatusCode)
	}
}
