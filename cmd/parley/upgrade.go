package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/outbound"
)

// defaultReleaseFeed is the feed that the release pipeline publishes with every release.
const defaultReleaseFeed = "https://github.com/alternayte/parley/releases/latest/download/releases.json"

// Release is one entry of the release feed.
type Release struct {
	Version    string   `json:"version"`
	Date       string   `json:"date,omitempty"`
	Migrations []string `json:"migrations" doc:"The migrations that the release adds"`
	Breaking   []string `json:"breaking" doc:"Changes that need an action before or after the upgrade"`
	Notes      string   `json:"notes,omitempty" doc:"The URL of the release notes"`
}

// UpgradeReport is the result of parley upgrade check.
type UpgradeReport struct {
	Current           string    `json:"current"`
	UpToDate          bool      `json:"up_to_date"`
	Next              *Release  `json:"next,omitempty" doc:"The next release after the current one: upgrade to it first"`
	Latest            string    `json:"latest,omitempty"`
	Newer             []Release `json:"newer" doc:"Every newer release, oldest first"`
	Breaking          []string  `json:"breaking" doc:"The breaking changes of every newer release"`
	PendingMigrations []string  `json:"pending_migrations,omitempty" doc:"Migrations of this version that the database lacks"`
}

// canonical turns a version into semver form: a v prefix, and git describe output (v1.2.3-4-gabc) as build
// metadata of its tag, so that it sorts after the tag and before the next release. A -dirty suffix is dropped.
func canonical(v string) string {
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	v = strings.TrimSuffix(v, "-dirty")
	if base, rest, ok := strings.Cut(v, "-"); ok {
		parts := strings.Split(rest, "-")
		if len(parts) >= 2 && strings.HasPrefix(parts[len(parts)-1], "g") && isDigits(parts[len(parts)-2]) {
			return base + "+" + strings.Join(parts[len(parts)-2:], ".")
		}
	}
	return v
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func readFeed(ctx context.Context, src string) ([]Release, error) {
	var raw []byte
	var err error
	switch {
	case src == "-":
		raw, err = io.ReadAll(os.Stdin)
	case strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://"):
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
		if rerr != nil {
			return nil, rerr
		}
		req.Header.Set("User-Agent", "parley/"+app.Version)
		roots, rerr := outbound.RootPool(os.Getenv("PARLEY_EXTRA_CA_FILE"))
		if rerr != nil {
			return nil, rerr
		}
		client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
		res, derr := client.Do(req)
		if derr != nil {
			return nil, fmt.Errorf("read the release feed %s: %w", src, derr)
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("read the release feed %s: HTTP %d", src, res.StatusCode)
		}
		raw, err = io.ReadAll(io.LimitReader(res.Body, 4<<20))
	default:
		raw, err = os.ReadFile(src)
	}
	if err != nil {
		return nil, fmt.Errorf("read the release feed: %w", err)
	}
	var feed struct {
		Releases []Release `json:"releases"`
	}
	if err := json.Unmarshal(raw, &feed); err != nil {
		return nil, fmt.Errorf("the release feed is not valid JSON: %w", err)
	}
	for _, r := range feed.Releases {
		if !semver.IsValid(canonical(r.Version)) {
			return nil, fmt.Errorf("the release feed has an invalid version %q", r.Version)
		}
	}
	return feed.Releases, nil
}

// upgradeCmd runs parley upgrade check (§15.5).
func upgradeCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "check" {
		return errors.New("usage: parley upgrade check [--feed url|path|-] [--current version] [--json]")
	}
	fs := flag.NewFlagSet("upgrade check", flag.ContinueOnError)
	defFeed := os.Getenv("PARLEY_RELEASE_FEED")
	if defFeed == "" {
		defFeed = defaultReleaseFeed
	}
	feed := fs.String("feed", defFeed, "the release feed: a URL, a path or - for stdin; default PARLEY_RELEASE_FEED or the GitHub release")
	current := fs.String("current", app.Version, "the version to upgrade from")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cur := canonical(*current)
	if !semver.IsValid(cur) {
		return fmt.Errorf("the current version %q is not a release version (a development build): give --current", *current)
	}
	releases, err := readFeed(ctx, *feed)
	if err != nil {
		return err
	}
	rep := UpgradeReport{Current: *current, Newer: []Release{}, Breaking: []string{}}
	for _, r := range releases {
		if semver.Compare(canonical(r.Version), cur) > 0 {
			rep.Newer = append(rep.Newer, r)
		}
	}
	slices.SortFunc(rep.Newer, func(a, b Release) int { return semver.Compare(canonical(a.Version), canonical(b.Version)) })
	rep.UpToDate = len(rep.Newer) == 0
	if !rep.UpToDate {
		rep.Next, rep.Latest = &rep.Newer[0], rep.Newer[len(rep.Newer)-1].Version
		for _, r := range rep.Newer {
			for _, b := range r.Breaking {
				rep.Breaking = append(rep.Breaking, r.Version+": "+b)
			}
		}
	}
	if url := os.Getenv("PARLEY_DATABASE_URL"); url != "" {
		if d, err := db.Open(ctx, url); err == nil {
			rep.PendingMigrations, _ = app.PendingMigrations(ctx, d)
			d.Close()
		}
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(rep)
	}
	defer func() {
		if len(rep.PendingMigrations) > 0 {
			fmt.Printf("the database lacks %d migrations of this version: run parley migrate first\n", len(rep.PendingMigrations))
		}
	}()
	if rep.UpToDate {
		fmt.Printf("%s is the latest release\n", *current)
	} else {
		fmt.Printf("current %s; next %s; latest %s\n", *current, rep.Next.Version, rep.Latest)
		for _, r := range rep.Newer {
			fmt.Printf("%s: %d migrations", r.Version, len(r.Migrations))
			if r.Notes != "" {
				fmt.Printf("; notes %s", r.Notes)
			}
			fmt.Println()
		}
		for _, b := range rep.Breaking {
			fmt.Println("breaking: " + b)
		}
		fmt.Println("upgrade one release at a time: migrations expand, then contract in the release after")
	}
	return nil
}
