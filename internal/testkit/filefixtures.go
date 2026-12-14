package testkit

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Canary is the person whose identity the fixture files carry (§23 fixtures).
const Canary = "Cnry91c2 Rae Voss"

// ExifJPEG returns a JPEG with GPS and camera owner EXIF (§23 fixture files).
func ExifJPEG(t testing.TB) []byte {
	t.Helper()
	tools := ScrubTools(t)
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-q", "-overwrite_original", "-GPSLatitude=52.0907", "-GPSLatitudeRef=N", "-GPSLongitude=5.1214", "-GPSLongitudeRef=E",
		"-OwnerName=" + Canary, "-Artist=" + Canary, "-XMP-dc:Creator=" + Canary, p}
	if out, err := execTool(tools.Exiftool, args...); err != nil {
		t.Fatalf("exiftool: %v: %s", err, out)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ReviewPDF returns a PDF with an author in its information, an incremental update that changes the author (the
// older author stays in the first revision), an annotation with an author and an embedded JPEG with EXIF.
func ReviewPDF(t testing.TB) []byte {
	t.Helper()
	img := ExifJPEG(t)
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /XObject << /Im1 5 0 R >> >> /Contents 4 0 R /Annots [7 0 R] >>")
	content := "q 100 0 0 100 50 50 cm /Im1 Do Q"
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
	offsets = append(offsets, b.Len())
	fmt.Fprintf(&b, "5 0 obj\n<< /Type /XObject /Subtype /Image /Width 16 /Height 16 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n", len(img))
	b.Write(img)
	b.WriteString("\nendstream\nendobj\n")
	obj("<< /Author (" + Canary + ") /Creator (Cnry91c2 Word) /Title (Review) >>")
	obj("<< /Type /Annot /Subtype /Text /Rect [10 10 30 30] /Contents (Please check) /T (" + Canary + ") /M (D:20260101120000Z) >>")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R /Info 6 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	// The incremental update: a new information dictionary. The first revision keeps the older author.
	inc := b.Len()
	b.WriteString("8 0 obj\n<< /Author (A. Reviewer) /Title (Review) >>\nendobj\n")
	xref2 := b.Len()
	fmt.Fprintf(&b, "xref\n8 1\n%010d 00000 n \ntrailer\n<< /Size 9 /Root 1 0 R /Info 8 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", inc, xref, xref2)
	return b.Bytes()
}

// ReviewDOCX returns a DOCX with the author, last-modified-by, template path, custom properties, people.xml,
// comments and tracked changes of the canary, and an embedded image with EXIF.
func ReviewDOCX(t testing.TB) []byte {
	t.Helper()
	parts := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Default Extension="jpeg" ContentType="image/jpeg"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/><Override PartName="/word/comments.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.comments+xml"/><Override PartName="/word/people.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.people+xml"/><Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/><Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/><Override PartName="/docProps/custom.xml" ContentType="application/vnd.openxmlformats-officedocument.custom-properties+xml"/></Types>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/><Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/><Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/custom-properties" Target="docProps/custom.xml"/></Relationships>`,
		"word/_rels/document.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/comments" Target="comments.xml"/><Relationship Id="rId2" Type="http://schemas.microsoft.com/office/2011/relationships/people" Target="people.xml"/><Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/image1.jpeg"/></Relationships>`,
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>The methods are sound.</w:t></w:r><w:ins w:id="1" w:author="` + Canary + `" w:date="2026-01-01T12:00:00Z"><w:r><w:t> Added text.</w:t></w:r></w:ins><w:del w:id="2" w:author="` + Canary + `" w:date="2026-01-01T12:00:00Z"><w:r><w:delText>Old text.</w:delText></w:r></w:del><w:commentRangeStart w:id="0"/><w:r><w:t>Claim.</w:t></w:r><w:commentRangeEnd w:id="0"/></w:p></w:body></w:document>`,
		"word/comments.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:comments xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:comment w:id="0" w:author="` + Canary + `" w:initials="RV" w:date="2026-01-01T12:00:00Z"><w:p><w:r><w:t>Needs a citation.</w:t></w:r></w:p></w:comment></w:comments>`,
		"word/people.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w15:people xmlns:w15="http://schemas.microsoft.com/office/word/2012/wordml"><w15:person w15:author="` + Canary + `"><w15:presenceInfo w15:providerId="None" w15:userId="cnry91c2.rae@acme.test"/></w15:person></w15:people>`,
		"docProps/core.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:creator>` + Canary + `</dc:creator><cp:lastModifiedBy>` + Canary + `</cp:lastModifiedBy></cp:coreProperties>`,
		"docProps/app.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties"><Template>C:\Users\cnry91c2\Templates\Review.dotm</Template><Company>Cnry91c2 University</Company></Properties>`,
		"docProps/custom.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/custom-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes"><property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="2" name="ReviewerName"><vt:lpwstr>` + Canary + `</vt:lpwstr></property></Properties>`,
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(parts))
	for n := range parts {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range append([]string{"[Content_Types].xml"}, slices.DeleteFunc(names, func(s string) bool { return s == "[Content_Types].xml" })...) {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(parts[n])); err != nil {
			t.Fatal(err)
		}
	}
	w, err := zw.Create("word/media/image1.jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(ExifJPEG(t)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// ExifTool runs exiftool from ScrubTools on a file and returns its output (for checks in tests).
func ExifTool(t testing.TB, args ...string) string {
	t.Helper()
	out, err := execTool(ScrubTools(t).Exiftool, args...)
	if err != nil {
		t.Fatalf("exiftool: %v: %s", err, out)
	}
	return string(out)
}

func execTool(cmd []string, args ...string) ([]byte, error) {
	c := execCommand(context.Background(), cmd[0], append(slices.Clone(cmd[1:]), args...)...)
	return c.CombinedOutput()
}
