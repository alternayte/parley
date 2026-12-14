package files

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// OOXMLScrubber cleans a docx, xlsx or pptx package with archive/zip and encoding/xml (D-15): it blanks the core and
// app properties, drops custom properties, thumbnails, custom XML and the people part, blanks the author and
// initials of comments, tracked changes and threaded comments, and cleans every media file with exiftool. A package
// with embedded documents is refused.
type OOXMLScrubber struct{ Tools Tools }

// dropped parts: the package loses them and every relationship and content type override to them.
func droppedPart(name string) bool {
	switch {
	case name == "docProps/custom.xml", strings.HasPrefix(name, "docProps/thumbnail."), strings.HasPrefix(name, "customXml/"),
		name == "word/people.xml", strings.HasPrefix(name, "xl/persons/"), name == "ppt/commentAuthors.xml":
		return true
	}
	return false
}

const emptyCore = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"></cp:coreProperties>`

const emptyApp = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties"></Properties>`

// Attributes and elements that name a person in comments, tracked changes and threaded comments.
var personAttrs = map[string]bool{"author": true, "initials": true, "displayName": true, "userId": true, "providerId": true}

// Scrub writes the clean package.
func (s OOXMLScrubber) Scrub(ctx context.Context, in, out string) (Report, error) {
	var r Report
	zr, err := zip.OpenReader(in)
	if err != nil {
		return r, fmt.Errorf("%w: the package is not a ZIP archive", ErrUnscrubbable)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.Contains(f.Name, "/embeddings/") {
			return r, fmt.Errorf("%w: the document holds embedded documents (%s); remove them and upload again", ErrUnscrubbable, path.Base(f.Name))
		}
	}
	dir, err := os.MkdirTemp("", "parley-ooxml-*")
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(dir)
	w, err := os.Create(out)
	if err != nil {
		return r, err
	}
	defer w.Close()
	zw := zip.NewWriter(w)
	for _, f := range zr.File {
		if droppedPart(f.Name) {
			r.add("OOXML:" + f.Name)
			continue
		}
		body, err := readZip(f)
		if err != nil {
			return r, fmt.Errorf("%w: %v", ErrUnscrubbable, err)
		}
		switch {
		case f.Name == "docProps/core.xml":
			r.add("OOXML:docProps/core.xml")
			body = []byte(emptyCore)
		case f.Name == "docProps/app.xml":
			r.add("OOXML:docProps/app.xml")
			body = []byte(emptyApp)
		case strings.HasSuffix(f.Name, ".rels"):
			if body, err = dropRelationships(body, f.Name, &r); err != nil {
				return r, fmt.Errorf("%w: %s: %v", ErrUnscrubbable, f.Name, err)
			}
		case f.Name == "[Content_Types].xml":
			if body, err = dropOverrides(body); err != nil {
				return r, fmt.Errorf("%w: %s: %v", ErrUnscrubbable, f.Name, err)
			}
		case strings.Contains(f.Name, "/media/"):
			if body, err = s.cleanMedia(ctx, dir, f.Name, body, &r); err != nil {
				return r, err
			}
		case strings.HasSuffix(f.Name, ".xml"):
			if body, err = blankPeople(body, f.Name, &r); err != nil {
				return r, fmt.Errorf("%w: %s: %v", ErrUnscrubbable, f.Name, err)
			}
		}
		hw, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate})
		if err != nil {
			return r, err
		}
		if _, err := hw.Write(body); err != nil {
			return r, err
		}
	}
	if err := zw.Close(); err != nil {
		return r, err
	}
	return r, w.Close()
}

func readZip(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 512<<20))
}

// cleanMedia runs the image scrubber on a media file of the package. A type without a scrubber is kept: it holds
// no metadata that exiftool reads.
func (s OOXMLScrubber) cleanMedia(ctx context.Context, dir, name string, body []byte, r *Report) ([]byte, error) {
	src := filepath.Join(dir, "in"+path.Ext(name))
	dst := filepath.Join(dir, "out"+path.Ext(name))
	if err := os.WriteFile(src, body, 0o600); err != nil {
		return nil, err
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	mime, err := Sniff(f, int64(len(body)))
	f.Close()
	if err != nil {
		return nil, err
	}
	sc := ScrubberFor(mime, s.Tools)
	if _, isImage := sc.(ImageScrubber); !isImage {
		return body, nil
	}
	rep, err := sc.Scrub(ctx, src, dst)
	if err != nil {
		return nil, err
	}
	for _, t := range rep.Removed {
		r.add(name + ":" + t)
	}
	return os.ReadFile(dst)
}

// rawTokens walks an XML document with encoding/xml and calls fn with the raw bytes of every start element. fn
// returns the bytes to write in its place, or nil to keep them.
func rawTokens(body []byte, fn func(se xml.StartElement, raw []byte) []byte) ([]byte, error) {
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = false
	var out bytes.Buffer
	last := int64(0)
	for {
		before := d.InputOffset()
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		after := d.InputOffset()
		if se, ok := tok.(xml.StartElement); ok {
			if repl := fn(se, body[before:after]); repl != nil {
				out.Write(body[last:before])
				out.Write(repl)
				last = after
			}
		}
	}
	out.Write(body[last:])
	return out.Bytes(), nil
}

var attrValue = func(name string) *regexp.Regexp {
	return regexp.MustCompile(`(\s` + regexp.QuoteMeta(name) + `\s*=\s*)("[^"]*"|'[^']*')`)
}

// blankPeople empties the attributes that name a person (author, initials, display name) and the text of
// xlsx comment authors.
func blankPeople(body []byte, name string, r *Report) ([]byte, error) {
	out, err := rawTokens(body, func(se xml.StartElement, raw []byte) []byte {
		changed := raw
		for _, a := range se.Attr {
			if personAttrs[a.Name.Local] && a.Value != "" {
				full := a.Name.Local
				if a.Name.Space != "" {
					full = a.Name.Space + ":" + a.Name.Local
				}
				changed = attrValue(full).ReplaceAll(changed, []byte(`${1}""`))
				r.add("OOXML:" + path.Base(name) + ":" + a.Name.Local)
			}
		}
		if len(changed) == len(raw) && bytes.Equal(changed, raw) {
			return nil
		}
		return changed
	})
	if err != nil {
		return nil, err
	}
	// xlsx comments list their authors as element text.
	if strings.HasPrefix(path.Base(name), "comments") && bytes.Contains(out, []byte("<authors>")) {
		re := regexp.MustCompile(`(<author>)[^<]*(</author>)`)
		if re.Match(out) {
			r.add("OOXML:" + path.Base(name) + ":author")
			out = re.ReplaceAll(out, []byte("${1}${2}"))
		}
	}
	return out, nil
}

// dropRelationships removes the relationships whose target is a dropped part.
func dropRelationships(body []byte, relsName string, r *Report) ([]byte, error) {
	base := path.Dir(path.Dir(relsName)) // "word/_rels/document.xml.rels" → "word"
	return rawTokens(body, func(se xml.StartElement, raw []byte) []byte {
		if se.Name.Local != "Relationship" {
			return nil
		}
		for _, a := range se.Attr {
			if a.Name.Local == "Target" {
				target := a.Value
				if !strings.HasPrefix(target, "/") {
					target = path.Join(base, target)
				}
				if droppedPart(strings.TrimPrefix(target, "/")) {
					return []byte{}
				}
			}
		}
		return nil
	})
}

// dropOverrides removes the content type overrides of dropped parts.
func dropOverrides(body []byte) ([]byte, error) {
	return rawTokens(body, func(se xml.StartElement, raw []byte) []byte {
		if se.Name.Local != "Override" {
			return nil
		}
		for _, a := range se.Attr {
			if a.Name.Local == "PartName" && droppedPart(strings.TrimPrefix(a.Value, "/")) {
				return []byte{}
			}
		}
		return nil
	})
}
