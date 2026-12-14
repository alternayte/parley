package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"
)

// ErrUnscrubbable is a file that cannot be cleaned: it is refused with the reason (D-15).
var ErrUnscrubbable = errors.New("the file cannot be cleaned of its metadata")

// Report lists what a scrub removed (§11.1). The uploader and auditors see it.
type Report struct {
	Removed []string `json:"removed"`
}

// JSON returns the report as stored text.
func (r Report) JSON() string {
	if r.Removed == nil {
		r.Removed = []string{}
	}
	b, _ := json.Marshal(r)
	return string(b)
}

func (r *Report) add(items ...string) {
	for _, i := range items {
		if i != "" && !slices.Contains(r.Removed, i) {
			r.Removed = append(r.Removed, i)
		}
	}
}

// Scrubber removes the metadata of one file type (D-15). It reads in and writes the clean file to out.
type Scrubber interface {
	Scrub(ctx context.Context, in, out string) (Report, error)
}

// Tools are the external programs that scrubbers run: each a command with its first arguments (C-01). The image
// holds exiftool and qpdf; tests may run them in a container.
type Tools struct {
	Exiftool []string
	Qpdf     []string
}

// DefaultTools runs exiftool and qpdf from PATH.
func DefaultTools() Tools { return Tools{Exiftool: []string{"exiftool"}, Qpdf: []string{"qpdf"}} }

const toolTimeout = 60 * time.Second

func run(ctx context.Context, cmd []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, cmd[0], append(slices.Clone(cmd[1:]), args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", cmd[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// ImageTypes are the image types that exiftool cleans.
var ImageTypes = []string{"image/jpeg", "image/png", "image/gif", "image/webp", "image/tiff"}

// OOXMLTypes are the Office Open XML types.
var OOXMLTypes = []string{
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation",
}

// ScrubberFor returns the scrubber of a type, or nil when Parley has none for it.
func ScrubberFor(mime string, t Tools) Scrubber {
	switch {
	case slices.Contains(ImageTypes, mime):
		return ImageScrubber{Tools: t}
	case mime == "application/pdf":
		return PDFScrubber{Tools: t}
	case slices.Contains(OOXMLTypes, mime):
		return OOXMLScrubber{Tools: t}
	}
	return nil
}

// ImageScrubber removes every metadata tag of an image with exiftool (D-15).
type ImageScrubber struct{ Tools Tools }

// Scrub writes the image without metadata.
func (s ImageScrubber) Scrub(ctx context.Context, in, out string) (Report, error) {
	var r Report
	tags, err := exifTags(ctx, s.Tools, in)
	if err != nil {
		return r, fmt.Errorf("%w: %v", ErrUnscrubbable, err)
	}
	r.add(tags...)
	_ = os.Remove(out)
	if _, err := run(ctx, s.Tools.Exiftool, "-q", "-all=", "-o", out, in); err != nil {
		return r, fmt.Errorf("%w: %v", ErrUnscrubbable, err)
	}
	return r, nil
}

// metaGroups are the exiftool groups that hold metadata (not the file structure).
var structural = []string{"ExifTool", "System", "File", "Composite", "JFIF", "PNG", "GIF", "RIFF", "PDF"}

// exifTags lists the metadata tags of a file as group:tag names, without their values.
func exifTags(ctx context.Context, t Tools, path string) ([]string, error) {
	out, err := run(ctx, t.Exiftool, "-j", "-G1", "-a", "-s", path)
	if err != nil {
		return nil, err
	}
	var list []map[string]any
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("read exiftool output: %w", err)
	}
	var tags []string
	for _, m := range list {
		for k := range m {
			group, _, _ := strings.Cut(k, ":")
			if k == "SourceFile" || slices.Contains(structural, group) {
				continue
			}
			tags = append(tags, k)
		}
	}
	sort.Strings(tags)
	return tags, nil
}

// Report returns the stored scrub report of an upload, if it has one.
func (u *Upload) Report() (Report, bool) {
	var r Report
	if u.ScrubReport == "" || json.Unmarshal([]byte(u.ScrubReport), &r) != nil {
		return r, false
	}
	if r.Removed == nil {
		r.Removed = []string{}
	}
	return r, true
}
