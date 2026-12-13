package db

// ExemptFromRLS lists the tables with an app_id column that are instance tables by design (§5).
// docs/security.md lists the same tables.
var ExemptFromRLS = map[string]bool{
	"apps":     true,
	"presence": true,
}
