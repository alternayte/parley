// Package enrichment adds OpenGraph previews to new messages (§11.3).
package enrichment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"golang.org/x/net/html"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/outbound"
)

// Fetch rules of §11.3.
const (
	FetchTimeout = 3 * time.Second
	MaxBody      = 1 << 20
	MaxRedirects = 3
	CacheTTL     = 24 * time.Hour
	workers      = 4
	queueSize    = 1024
)

// Cache states.
const (
	StatusOK     = "ok"
	StatusFailed = "failed"
)

type job struct{ appID, messageID uuid.UUID }

// Enricher fetches previews for queued messages on this node. A message lost with a node restart gets no preview,
// as a failed fetch gets none.
type Enricher struct {
	DB    *db.DB
	Guard *outbound.Guard
	Log   *slog.Logger
	// The media proxy of policy channels (§11.3): the store, the scrub tools and the keyring that signs media IDs.
	Store files.Store
	Tools *files.Tools
	Keys  *apps.Keyring

	queue  chan job
	once   sync.Once
	client *http.Client
}

// New returns an enricher.
func New(d *db.DB, g *outbound.Guard, log *slog.Logger) *Enricher {
	return &Enricher{DB: d, Guard: g, Log: log, queue: make(chan job, queueSize)}
}

// Queue asks for a preview of a new message whose text has a URL. It never blocks: a full queue drops the job.
func (e *Enricher) Queue(appID, messageID uuid.UUID, text string) {
	if messages.FirstURL(text) == "" {
		return
	}
	select {
	case e.queue <- job{appID, messageID}:
	default:
		e.Log.Warn("enrichment queue full: the message gets no preview", "message_id", messageID)
	}
}

// Run works the queue until ctx ends.
func (e *Enricher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case j := <-e.queue:
					if err := e.Enrich(ctx, j.appID, j.messageID); err != nil && ctx.Err() == nil {
						e.Log.Warn("enrichment failed", "message_id", j.messageID, "error", err)
					}
				}
			}
		})
	}
	wg.Wait()
}

// Enrich fetches the preview of the first URL of a message and adds it. A refused or failed fetch adds nothing.
func (e *Enricher) Enrich(ctx context.Context, appID, messageID uuid.UUID) error {
	var target string
	var policy bool
	err := e.DB.InApp(ctx, appID, func(ctx context.Context) error {
		m, err := messages.Get(ctx, appID, messageID)
		if err != nil {
			return err
		}
		if m.Type == messages.TypeDeleted || m.Erased {
			return nil
		}
		ch, err := channels.Get(ctx, appID, ids.CID(m.CID))
		if err != nil {
			return err
		}
		ct, err := channeltypes.Get(ctx, appID, ch.Type)
		if err != nil {
			return err
		}
		// A record channel gets no previews: a preview is plain data about encrypted content (§10.1).
		if !ct.Config.Features.URLEnrichment || ch.Record {
			return nil
		}
		target = messages.FirstURL(m.Text)
		policy = ch.PolicyVersionID != nil
		return nil
	})
	if err != nil || target == "" {
		return err
	}
	p, err := e.preview(ctx, target)
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	if policy {
		// A viewer's browser never fetches a third-party URL because of a policy channel message (§9.6): Parley
		// fetches the image, cleans it and serves it through the media proxy (§11.3). A failed fetch keeps no image.
		img := p.ImageURL
		p.ImageURL = ""
		if img != "" {
			if id, err := e.media(ctx, appID, img); err != nil {
				e.Log.Info("preview image fetch failed", "error", err)
			} else {
				p.ImageURL = "/v1/media/" + id
			}
		}
	}
	return e.DB.InApp(ctx, appID, func(ctx context.Context) error {
		_, err := messages.SetPreview(ctx, appID, messageID, *p)
		return err
	})
}

// preview returns the cached or fetched preview of a URL, or nil when the fetch failed.
func (e *Enricher) preview(ctx context.Context, target string) (*messages.Preview, error) {
	sum := sha256.Sum256([]byte(target))
	key := hex.EncodeToString(sum[:])
	var cached *URLPreview
	err := e.DB.InInstance(ctx, func(ctx context.Context) error {
		var err error
		cached, err = drel.NewTxRepository(drel.MustFromContext(ctx), URLPreviewMeta).AsNoTracking().
			Where(drel.And(URLPreviews.ID.Eq(key), URLPreviews.UpdatedAt.GT(time.Now().Add(-CacheTTL)))).FirstOrNil(ctx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("load preview cache: %w", err)
	}
	if cached != nil {
		if cached.Status != StatusOK {
			return nil, nil
		}
		var p messages.Preview
		if err := json.Unmarshal(cached.Data.Raw, &p); err != nil {
			return nil, err
		}
		return &p, nil
	}
	p, fetchErr := e.fetch(ctx, target)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	status, data := StatusOK, []byte("{}")
	if fetchErr != nil || p == nil {
		status = StatusFailed
		if fetchErr != nil {
			e.Log.Info("preview fetch failed", "error", fetchErr)
		}
		p = nil
	} else if data, err = json.Marshal(p); err != nil {
		return nil, err
	}
	err = e.DB.InInstance(ctx, func(ctx context.Context) error {
		_, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO url_previews (url_hash, data, status) VALUES ($1, $2, $3)
			ON CONFLICT (url_hash) DO UPDATE SET data = EXCLUDED.data, status = EXCLUDED.status, updated_at = now()`, key, data, status)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("store preview cache: %w", err)
	}
	return p, nil
}

// Purge deletes cache rows older than the cache time.
func Purge(ctx context.Context) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM url_previews WHERE updated_at < now() - interval '24 hours'`)
	return err
}

var errNotHTML = errors.New("the answer is not text/html")

func (e *Enricher) fetch(ctx context.Context, target string) (*messages.Preview, error) {
	e.once.Do(func() { e.client = e.Guard.Client(FetchTimeout, MaxRedirects) })
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("User-Agent", "Parley link preview")
	res, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", res.StatusCode)
	}
	if mt, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); mt != "text/html" {
		return nil, errNotHTML
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxBody {
		return nil, fmt.Errorf("the page is larger than %d bytes", MaxBody)
	}
	p := Parse(string(body), res.Request.URL)
	if p.Title == "" && p.Description == "" {
		return nil, nil
	}
	p.URL = target
	return p, nil
}

// Parse reads the OpenGraph tags of a page; <title> and the description meta tag are the fallbacks.
func Parse(page string, base *url.URL) *messages.Preview {
	p := &messages.Preview{}
	var title, desc string
	z := html.NewTokenizer(strings.NewReader(page))
	inTitle := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			if p.Title == "" {
				p.Title = title
			}
			if p.Description == "" {
				p.Description = desc
			}
			p.Title = clip(p.Title, 300)
			p.Description = clip(p.Description, 1000)
			p.SiteName = clip(p.SiteName, 200)
			return p
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			switch t.Data {
			case "title":
				inTitle = true
			case "meta":
				var prop, content string
				for _, a := range t.Attr {
					switch strings.ToLower(a.Key) {
					case "property", "name":
						prop = strings.ToLower(a.Val)
					case "content":
						content = a.Val
					}
				}
				switch prop {
				case "og:title":
					p.Title = content
				case "og:description":
					p.Description = content
				case "og:site_name":
					p.SiteName = content
				case "og:image":
					if u, err := base.Parse(content); err == nil && (u.Scheme == "https" || u.Scheme == "http") && len(u.String()) <= 2048 {
						p.ImageURL = u.String()
					}
				case "description":
					desc = content
				}
			}
		case html.TextToken:
			if inTitle && title == "" {
				title = strings.TrimSpace(string(z.Text()))
			}
		case html.EndTagToken:
			if t, _ := z.TagName(); string(t) == "title" {
				inTitle = false
			}
		}
	}
}

func clip(s string, n int) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "")
	for utf8.RuneCountInString(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}
