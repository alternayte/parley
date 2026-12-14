package db

import "strings"

// ExemptFromRLS lists the tables of schema parley that are instance tables by design and have no
// row-level security policy, with the reason. docs/security.md lists the same tables.
var ExemptFromRLS = map[string]string{
	"apps":                   "the app registry; the API key lookup runs before an app is known",
	"presence":               "instance-wide presence cache keyed by app",
	"nodes":                  "the live nodes of the instance and their heartbeats",
	"consumer_checkpoints":   "dispatcher cursors of the instance",
	"dispatch_config":        "the dispatcher partition count of the instance",
	"drel_migrations":        "the migration history",
	"dashboard_setup_tokens": "one-time links for the first instance admin",
	"url_previews":           "instance-wide cache of fetched public URL previews, keyed by URL hash",
	"job_runs":               "the last run of each periodic job of the instance",
	"instance_settings":      "the one row of instance settings (bridges, ingest, delivery limits)",
	"access_tokens":          "management API tokens; the lookup by hash runs before the app is known; only hashes are stored",
	"device_codes":           "pending parley login requests before any app or account is known; no secret is stored",
	"ingest_inbox":           "processed ingest command IDs; each ID starts with its app ID, which the worker checks",
}

// ExemptPrefixes lists table name prefixes of instance tables: auth_ holds dashboard accounts (auth-all).
var ExemptPrefixes = []string{"auth_"}

// IsExemptFromRLS reports whether a table may have no row-level security policy.
func IsExemptFromRLS(table string) bool {
	if _, ok := ExemptFromRLS[table]; ok {
		return true
	}
	for _, p := range ExemptPrefixes {
		if strings.HasPrefix(table, p) {
			return true
		}
	}
	return false
}
