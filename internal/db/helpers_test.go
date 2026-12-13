package db_test

import (
	"io/fs"
	"strings"
	"testing"
)

func countUp(t *testing.T, set fs.FS) int {
	t.Helper()
	entries, err := fs.ReadDir(set, ".")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".up.sql") {
			n++
		}
	}
	return n
}
