package files

import (
	"archive/zip"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
)

// OOXML types by the main part of the package.
var ooxml = map[string]string{
	"word/document.xml":    "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xl/workbook.xml":      "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"ppt/presentation.xml": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}

// Sniff returns the type of a file from its content, never from its name (§11.1). A ZIP archive that holds an
// Office Open XML package is that document type.
func Sniff(f *os.File, size int64) (string, error) {
	head := make([]byte, 512)
	n, err := f.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return "", err
	}
	t, _, _ := mime.ParseMediaType(http.DetectContentType(head[:n]))
	if t != "application/zip" {
		return t, nil
	}
	z, err := zip.NewReader(f, size)
	if err != nil {
		return t, nil
	}
	hasTypes := false
	main := ""
	for _, e := range z.File {
		if e.Name == "[Content_Types].xml" {
			hasTypes = true
		}
		if m, ok := ooxml[e.Name]; ok {
			main = m
		}
	}
	if hasTypes && main != "" {
		return main, nil
	}
	return t, nil
}

// Disposition is a Content-Disposition value that names the file and asks for a download.
func Disposition(name string) string {
	if name == "" {
		name = "file"
	}
	return mime.FormatMediaType("attachment", map[string]string{"filename": strings.ReplaceAll(name, "\"", "")})
}

func mimeExtensions(t string) ([]string, error) { return mime.ExtensionsByType(t) }
