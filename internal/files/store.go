// Package files holds uploads, the object store and content sniffing (§11.1).
package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// PresignTTL is how long a presigned download URL works (§11.1).
const PresignTTL = 5 * time.Minute

// ErrNoObject means the object store has no object under the key.
var ErrNoObject = errors.New("object not found")

// Store is an object store: local disk or S3-compatible (C-06).
type Store interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	// Presign returns a URL that downloads the object for PresignTTL, or "" when the store serves no URLs.
	Presign(ctx context.Context, key, fileName string) (string, error)
	// List calls fn with the key of every object, for backups.
	List(ctx context.Context, fn func(key string) error) error
}

// Open returns the store of PARLEY_STORAGE: disk:/path or s3://bucket/prefix. S3 credentials come from the standard
// AWS variables; endpoint is PARLEY_S3_ENDPOINT for MinIO and other S3-compatible stores.
func Open(ctx context.Context, spec, endpoint string) (Store, error) {
	switch {
	case strings.HasPrefix(spec, "disk:"):
		return NewDisk(strings.TrimPrefix(spec, "disk:"))
	case strings.HasPrefix(spec, "s3://"):
		u, err := url.Parse(spec)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("PARLEY_STORAGE %q: use s3://bucket/prefix", spec)
		}
		cfg, err := config.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("load S3 configuration: %w", err)
		}
		if cfg.Region == "" {
			cfg.Region = "us-east-1"
		}
		client := s3.NewFromConfig(cfg, func(o *s3.Options) {
			if endpoint != "" {
				o.BaseEndpoint = aws.String(endpoint)
				o.UsePathStyle = true
			}
		})
		return &S3{Client: client, Bucket: u.Host, Prefix: strings.Trim(u.Path, "/")}, nil
	}
	return nil, fmt.Errorf("PARLEY_STORAGE %q: use disk:/path or s3://bucket/prefix", spec)
}

// Disk stores objects as files under a root folder.
type Disk struct{ Root string }

// NewDisk returns a disk store and makes the root folder.
func NewDisk(root string) (*Disk, error) {
	if root == "" {
		return nil, errors.New("disk storage needs a folder")
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("make the storage folder: %w", err)
	}
	return &Disk{Root: root}, nil
}

func (d *Disk) path(key string) (string, error) {
	p := filepath.Join(d.Root, filepath.FromSlash(key))
	if !strings.HasPrefix(p, filepath.Clean(d.Root)+string(filepath.Separator)) {
		return "", fmt.Errorf("object key %q leaves the storage folder", key)
	}
	return p, nil
}

// Put writes an object through a temporary file, so a reader never sees half an object.
func (d *Disk) Put(_ context.Context, key string, r io.Reader, _ int64, _ string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return fmt.Errorf("store object: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".upload-*")
	if err != nil {
		return fmt.Errorf("store object: %w", err)
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(f.Name())
		return fmt.Errorf("store object: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("store object: %w", err)
	}
	if err := os.Rename(f.Name(), p); err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("store object: %w", err)
	}
	return nil
}

// Get opens an object.
func (d *Disk) Get(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoObject
	}
	return f, err
}

// Delete removes an object. A missing object is not an error.
func (d *Disk) Delete(_ context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete object: %w", err)
	}
	return nil
}

// Presign returns "": the disk store serves objects through Parley only.
func (d *Disk) Presign(context.Context, string, string) (string, error) { return "", nil }

// List walks the root folder; files of unfinished writes are left out.
func (d *Disk) List(ctx context.Context, fn func(key string) error) error {
	root := filepath.Clean(d.Root)
	return filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), ".upload-") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(rel))
	})
}

// S3 stores objects in an S3-compatible bucket.
type S3 struct {
	Client *s3.Client
	Bucket string
	Prefix string
	// TTL overrides PresignTTL (the expiry test only).
	TTL time.Duration
}

func (s *S3) key(k string) string {
	if s.Prefix == "" {
		return k
	}
	return s.Prefix + "/" + k
}

// Put uploads an object in one request: objects are at most 500 MB (the largest max_file_size), well below the
// 5 GB limit of PutObject. A seekable body lets the SDK sign and retry it.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := s.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.Bucket, Key: aws.String(s.key(key)),
		Body: r, ContentLength: aws.Int64(size), ContentType: aws.String(contentType)})
	if err != nil {
		return fmt.Errorf("store object: %w", err)
	}
	return nil
}

// Get opens an object.
func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	out, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: aws.String(s.key(key))})
	if err != nil {
		var nsk interface{ ErrorCode() string }
		if errors.As(err, &nsk) && (nsk.ErrorCode() == "NoSuchKey" || nsk.ErrorCode() == "NotFound") {
			return nil, ErrNoObject
		}
		return nil, fmt.Errorf("read object: %w", err)
	}
	return out.Body, nil
}

// Delete removes an object.
func (s *S3) Delete(ctx context.Context, key string) error {
	if _, err := s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: aws.String(s.key(key))}); err != nil {
		return fmt.Errorf("delete object: %w", err)
	}
	return nil
}

// List pages through the objects under the prefix.
func (s *S3) List(ctx context.Context, fn func(key string) error) error {
	in := &s3.ListObjectsV2Input{Bucket: &s.Bucket}
	if s.Prefix != "" {
		in.Prefix = aws.String(s.Prefix + "/")
	}
	pages := s3.NewListObjectsV2Paginator(s.Client, in)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list objects: %w", err)
		}
		for _, o := range page.Contents {
			key := aws.ToString(o.Key)
			if s.Prefix != "" {
				key = strings.TrimPrefix(key, s.Prefix+"/")
			}
			if err := fn(key); err != nil {
				return err
			}
		}
	}
	return nil
}

// Presign returns a GET URL that works for PresignTTL and names the file for the browser.
func (s *S3) Presign(ctx context.Context, key, fileName string) (string, error) {
	ttl := PresignTTL
	if s.TTL > 0 {
		ttl = s.TTL
	}
	req, err := s3.NewPresignClient(s.Client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: aws.String(s.key(key)),
		ResponseContentDisposition: aws.String(Disposition(fileName))}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", fmt.Errorf("presign object: %w", err)
	}
	return req.URL, nil
}
