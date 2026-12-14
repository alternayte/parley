package app_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/testkit"
)

// noCanary fails when the canary or a part of it appears in the bytes.
func noCanary(t *testing.T, what string, b []byte) {
	t.Helper()
	for _, c := range []string{testkit.Canary, "Cnry91c2", "cnry91c2", "52.09", "Rae Voss"} {
		if bytes.Contains(b, []byte(c)) {
			t.Errorf("%s still holds %q", what, c)
		}
	}
}

// exifOf writes b to a file and returns the exiftool listing of every tag.
func exifOf(t *testing.T, b []byte, ext string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f"+ext)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return testkit.ExifTool(t, "-a", "-G1", "-s", p)
}

func TestSCN_FILE_003_ScrubbingInPolicyChannels(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	raeC := rf.user(t, rae)
	download := func(id string) []byte {
		st, body, _ := rf.user(t, eve).download("/v1/uploads/" + id)
		if st != http.StatusOK {
			t.Fatalf("eve downloads %s: %d %s", id, st, body)
		}
		return body
	}
	upload := func(name string, b []byte) map[string]any {
		r := raeC.upload("review:m1", name, b)
		if r.Status != http.StatusOK {
			t.Fatalf("upload %s: %d %s", name, r.Status, r.Body)
		}
		up := r.JSON(t)
		if up["scrub"] != "done" {
			t.Fatalf("upload %s: %v", name, up)
		}
		raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "file", "attachments": []map[string]any{{"upload_id": up["id"]}}})
		return up
	}
	// The JPEG: no GPS, no owner.
	jpg := upload("photo.jpg", testkit.ExifJPEG(t))
	if r := jpg["scrub_report"].(map[string]any)["removed"]; !strings.Contains(toJSON(t, r), "GPS") {
		t.Fatalf("report %v", r)
	}
	clean := download(jpg["id"].(string))
	tags := exifOf(t, clean, ".jpg")
	if strings.Contains(tags, "GPS") || strings.Contains(tags, "Owner") || strings.Contains(tags, "Artist") {
		t.Fatalf("the clean JPEG has: %s", tags)
	}
	noCanary(t, "jpeg", clean)

	// The PDF: no author in any revision, no annotation author, no EXIF in the embedded image.
	pdf := download(upload("review.pdf", testkit.ReviewPDF(t))["id"].(string))
	noCanary(t, "pdf", pdf)
	if bytes.Count(pdf, []byte("%%EOF")) != 1 {
		t.Error("the clean PDF still has an incremental update")
	}
	expanded := qpdfExpand(t, pdf)
	noCanary(t, "expanded pdf", expanded)
	if bytes.Contains(expanded, []byte("/Author")) || bytes.Contains(expanded, []byte("A. Reviewer")) {
		t.Error("the clean PDF keeps an author")
	}

	// The DOCX: no author anywhere, no people.xml, no custom properties, no template path, a clean image.
	docx := download(upload("review.docx", testkit.ReviewDOCX(t))["id"].(string))
	zr, err := zip.NewReader(bytes.NewReader(docx), int64(len(docx)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name == "word/people.xml" || f.Name == "docProps/custom.xml" {
			t.Errorf("%s is still in the package", f.Name)
		}
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		noCanary(t, f.Name, b)
		if bytes.Contains(b, []byte("Templates")) || bytes.Contains(b, []byte("Company")) {
			t.Errorf("%s keeps the template or the company", f.Name)
		}
		if strings.HasPrefix(f.Name, "word/media/") {
			if tags := exifOf(t, b, ".jpg"); strings.Contains(tags, "GPS") || strings.Contains(tags, "Owner") {
				t.Errorf("the embedded image has: %s", tags)
			}
		}
	}

	// The ZIP: refused with the reason.
	p := raeC.upload("review:m1", "notes.zip", zipBytes(t)).JSON(t)
	if p["code"] != "file_type_refused" || !strings.Contains(p["detail"].(string), "unscrubbed_types") {
		t.Fatalf("zip answers %v", p)
	}
	// A document with embedded documents is refused.
	var emb bytes.Buffer
	zw := zip.NewWriter(&emb)
	zr2, _ := zip.NewReader(bytes.NewReader(testkit.ReviewDOCX(t)), int64(len(testkit.ReviewDOCX(t))))
	for _, f := range zr2.File {
		w, _ := zw.Create(f.Name)
		rc, _ := f.Open()
		_, _ = io.Copy(w, rc)
		rc.Close()
	}
	w, _ := zw.Create("word/embeddings/oleObject1.bin")
	_, _ = w.Write([]byte("embedded"))
	_ = zw.Close()
	if p := raeC.upload("review:m1", "embedded.docx", emb.Bytes()).JSON(t); p["code"] != "scrub_refused" {
		t.Fatalf("embedded docx answers %v", p)
	}

	// Before the scrub is done, members get 409 on attach and download.
	id := uuid.New()
	rec := &files.Received{MIME: "application/pdf", Size: 1, SHA256: "00"}
	rf.Must(t, func(ctx context.Context) error {
		_, err := files.Insert(ctx, files.SaveInput{AppID: rf.Acme.ID(), CID: "review:m1", UserID: rae, Name: "pending.pdf"}, id, rec, files.ScrubPending)
		return err
	})
	if p := raeC.do("POST", "/v1/channels/review/m1/messages", map[string]any{"text": "x", "attachments": []map[string]any{{"upload_id": id.String()}}}); p.Status != http.StatusConflict {
		t.Fatalf("attach while pending: %d %s", p.Status, p.Body)
	}
	if st, _, _ := rf.user(t, eve).download("/v1/uploads/" + id.String()); st != http.StatusConflict {
		t.Fatalf("download while pending: %d", st)
	}
}

// qpdfExpand returns the PDF with every stream uncompressed, as qpdf writes it.
func qpdfExpand(t *testing.T, pdf []byte) []byte {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.pdf"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(in, pdf, 0o600); err != nil {
		t.Fatal(err)
	}
	q := testkit.ScrubTools(t).Qpdf
	cmd := exec.Command(q[0], append(q[1:], "--qdf", "--stream-data=uncompress", "--object-streams=disable", in, out)...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("qpdf: %v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSCN_FILE_004_FileNamesReplace(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	raeC := rf.user(t, rae)
	up := raeC.upload("review:m1", "Review_Canary_Rae_Voss.pdf", testkit.ReviewPDF(t)).JSON(t)
	if up["name"] != "Review_Canary_Rae_Voss.pdf" {
		t.Fatalf("rae's upload view %v", up)
	}
	m := raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "my review",
		"attachments": []map[string]any{{"upload_id": up["id"]}}, "confirm_name_guard": true}).JSON(t)
	id := m["id"].(string)
	for _, viewer := range []string{"ana", "eve"} {
		got := rf.user(t, testkit.ID(viewer)).must(http.StatusOK, "GET", "/v1/messages/"+id, nil).JSON(t)
		name := got["attachments"].([]any)[0].(map[string]any)["name"]
		if name != "attachment-1.pdf" {
			t.Fatalf("%s sees the file as %v", viewer, name)
		}
	}
	report := "/v1/uploads/" + up["id"].(string) + "/report"
	if r := raeC.must(http.StatusOK, "GET", report, nil).JSON(t); r["original_name"] != "Review_Canary_Rae_Voss.pdf" {
		t.Fatalf("rae's report %v", r)
	}
	rf.Server.must(http.StatusOK, "GET", report, nil)
	rf.user(t, eve).must(http.StatusNotFound, "GET", report, nil)
	rf.user(t, ana).must(http.StatusNotFound, "GET", report, nil)
}
