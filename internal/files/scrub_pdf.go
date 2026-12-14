package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// PDFScrubber cleans a PDF (D-15): it removes annotation author, date and reply fields, embedded files,
// JavaScript, form field values, XMP and the document information with pdfcpu, cleans every embedded JPEG, lets
// exiftool remove the document metadata, and lets qpdf rewrite the file without incremental updates.
type PDFScrubber struct{ Tools Tools }

// Annotation fields that name or date a person.
var annotPersonal = []string{"T", "M", "CreationDate", "IRT", "RT", "NM", "Subj"}

// Scrub writes the clean PDF.
func (s PDFScrubber) Scrub(ctx context.Context, in, out string) (Report, error) {
	var r Report
	f, err := os.Open(in)
	if err != nil {
		return r, err
	}
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	pc, err := api.ReadContext(ctx, f, conf)
	f.Close()
	if err != nil {
		return r, fmt.Errorf("%w: the PDF does not parse: %v", ErrUnscrubbable, err)
	}
	if pc.XRefTable.Encrypt != nil {
		return r, fmt.Errorf("%w: the PDF is encrypted", ErrUnscrubbable)
	}
	if err := cleanPDF(pc, &r); err != nil {
		return r, err
	}
	dir, err := os.MkdirTemp("", "parley-pdf-*")
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(dir)
	stage := filepath.Join(dir, "stage.pdf")
	w, err := os.Create(stage)
	if err != nil {
		return r, err
	}
	if err := api.WriteContext(ctx, pc, w); err != nil {
		w.Close()
		return r, fmt.Errorf("%w: write the PDF: %v", ErrUnscrubbable, err)
	}
	if err := w.Close(); err != nil {
		return r, err
	}
	tags, err := exifTags(ctx, s.Tools, stage)
	if err == nil {
		r.add(tags...)
	}
	if _, err := run(ctx, s.Tools.Exiftool, "-q", "-overwrite_original", "-all:all=", stage); err != nil {
		return r, fmt.Errorf("%w: %v", ErrUnscrubbable, err)
	}
	_ = os.Remove(out)
	// exiftool writes PDF changes as an incremental update; qpdf writes one revision only.
	if _, err := run(ctx, s.Tools.Qpdf, "--object-streams=disable", stage, out); err != nil {
		return r, fmt.Errorf("%w: %v", ErrUnscrubbable, err)
	}
	return r, nil
}

// cleanPDF removes the personal and active parts of a parsed PDF.
func cleanPDF(pc *model.Context, r *Report) error {
	x := pc.XRefTable
	if x.Info != nil {
		r.add("PDF:Info")
		if e, ok := x.Table[x.Info.ObjectNumber.Value()]; ok {
			e.Object = types.Dict{}
		}
		x.Info = nil
	}
	for _, e := range x.Table {
		if e == nil || e.Free || e.Object == nil {
			continue
		}
		switch o := e.Object.(type) {
		case types.Dict:
			cleanDict(o, r)
		case types.StreamDict:
			cleanDict(o.Dict, r)
			if t := o.Type(); t != nil && (*t == "EmbeddedFile" || *t == "Metadata") {
				r.add("PDF:" + *t)
				e.Object = types.Dict{}
				continue
			}
			if st := o.Subtype(); st != nil && *st == "Image" && hasFilter(o, "DCTDecode") {
				clean, removed := StripJPEG(o.Raw)
				if removed {
					r.add("PDF:EmbeddedImageMetadata")
					o.Raw = clean
					l := int64(len(clean))
					o.StreamLength = &l
					o.Update("Length", types.Integer(l))
					e.Object = o
				}
			}
		}
	}
	return nil
}

func hasFilter(sd types.StreamDict, name string) bool {
	f, _ := sd.Find("Filter")
	switch v := f.(type) {
	case types.Name:
		return v.Value() == name
	case types.Array:
		for _, n := range v {
			if nn, ok := n.(types.Name); ok && nn.Value() == name {
				return true
			}
		}
	}
	return false
}

// cleanDict removes the personal and active entries of one dictionary.
func cleanDict(d types.Dict, r *Report) {
	if _, ok := d["Metadata"]; ok {
		r.add("PDF:XMP")
		delete(d, "Metadata")
	}
	for _, k := range []string{"AA", "JS"} {
		if _, ok := d[k]; ok {
			r.add("PDF:JavaScript")
			delete(d, k)
		}
	}
	if s, ok := d["S"].(types.Name); ok && (s.Value() == "JavaScript" || s.Value() == "Launch") {
		r.add("PDF:JavaScript")
		d["S"] = types.Name("Named")
		d["N"] = types.Name("NextPage")
	}
	if oa, ok := d["OpenAction"].(types.Dict); ok {
		if s, ok := oa["S"].(types.Name); ok && s.Value() == "JavaScript" {
			r.add("PDF:JavaScript")
			delete(d, "OpenAction")
		}
	}
	if names, ok := d["Names"].(types.Dict); ok {
		for _, k := range []string{"JavaScript", "EmbeddedFiles"} {
			if _, ok := names[k]; ok {
				r.add("PDF:" + k)
				delete(names, k)
			}
		}
	}
	if _, ok := d["FT"]; ok { // a form field
		if _, ok := d["V"]; ok {
			r.add("PDF:FormFieldValue")
			delete(d, "V")
		}
	}
	if st, ok := d["Subtype"].(types.Name); ok && isAnnotation(d) {
		for _, k := range annotPersonal {
			if _, ok := d[k]; ok {
				r.add("PDF:Annotation" + k)
				delete(d, k)
			}
		}
		if st.Value() == "FileAttachment" {
			r.add("PDF:EmbeddedFiles")
			delete(d, "FS")
			d["Subtype"] = types.Name("Text")
		}
	}
	if _, ok := d["EF"]; ok { // a file specification with an embedded file
		r.add("PDF:EmbeddedFiles")
		delete(d, "EF")
	}
}

func isAnnotation(d types.Dict) bool {
	if t, ok := d["Type"].(types.Name); ok {
		return t.Value() == "Annot"
	}
	_, hasRect := d["Rect"]
	return hasRect
}

// StripJPEG removes the APP1 to APP13 and APP15 segments and comments of a JPEG (EXIF, XMP, IPTC). It keeps APP0
// (JFIF), APP14 (Adobe colour data) and the image data. It reports whether it removed a segment.
func StripJPEG(b []byte) ([]byte, bool) {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return b, false
	}
	out := []byte{0xFF, 0xD8}
	removed := false
	i := 2
	for i+4 <= len(b) {
		if b[i] != 0xFF {
			return b, false
		}
		marker := b[i+1]
		if marker == 0xDA { // start of scan: the rest is image data
			out = append(out, b[i:]...)
			return out, removed
		}
		n := int(b[i+2])<<8 | int(b[i+3])
		if n < 2 || i+2+n > len(b) {
			return b, false
		}
		seg := b[i : i+2+n]
		if (marker >= 0xE1 && marker <= 0xED) || marker == 0xEF || marker == 0xFE {
			removed = true
		} else {
			out = append(out, seg...)
		}
		i += 2 + n
	}
	return b, false
}
