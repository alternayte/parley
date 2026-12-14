// Command licensecheck fails when a dependency that Parley ships has a licence outside C-10: MIT, BSD, Apache-2.0,
// ISC, MPL-2.0, LGPL, GPL-3.0, AGPL-3.0 or PostgreSQL. It checks the Go modules that the parley binary and the Go
// SDK link, and the npm production dependencies of the dashboard and the SDK packages.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// spdxAllowed are the SPDX IDs that C-10 allows.
var spdxAllowed = regexp.MustCompile(`^(MIT|MIT-0|0BSD|BSD-2-Clause|BSD-3-Clause|Apache-2\.0|ISC|MPL-2\.0|LGPL-[0-9.]+(-only|-or-later)?|GPL-3\.0(-only|-or-later)?|AGPL-3\.0(-only|-or-later)?|PostgreSQL)$`)

// textRules name a licence from the text of a LICENSE file. The first match wins; refused texts come first.
var textRules = []struct {
	re      *regexp.Regexp
	name    string
	allowed bool
}{
	{regexp.MustCompile(`(?i)Business Source License|Server Side Public License|Elastic License|Commons Clause|Six Labors Split License`), "source-available", false},
	{regexp.MustCompile(`(?i)GNU AFFERO GENERAL PUBLIC LICENSE\s+Version 3`), "AGPL-3.0", true},
	{regexp.MustCompile(`(?i)GNU LESSER GENERAL PUBLIC LICENSE`), "LGPL", true},
	{regexp.MustCompile(`(?i)GNU GENERAL PUBLIC LICENSE\s+Version 3`), "GPL-3.0", true},
	{regexp.MustCompile(`(?i)GNU GENERAL PUBLIC LICENSE`), "GPL-2.0", false},
	{regexp.MustCompile(`(?i)Mozilla Public License,? (Version|v\.?) ?2\.0`), "MPL-2.0", true},
	{regexp.MustCompile(`(?i)Apache License,?\s+Version 2\.0`), "Apache-2.0", true},
	{regexp.MustCompile(`(?i)PostgreSQL License|Permission to use, copy, modify, and distribute this software and its documentation for any purpose, without fee, and without a written agreement`), "PostgreSQL", true},
	{regexp.MustCompile(`(?i)Permission to use, copy, modify, and(/or)? distribute this software for any purpose with or without fee`), "ISC", true},
	{regexp.MustCompile(`(?i)Permission is hereby granted, free of charge`), "MIT", true},
	{regexp.MustCompile(`(?i)Redistribution and use in source and binary forms`), "BSD", true},
}

// verbose lists every dependency with its licence (-v).
var verbose = len(os.Args) > 1 && os.Args[1] == "-v"

func main() {
	var problems []string
	problems = append(problems, checkGo(".", "./cmd/parley")...)
	problems = append(problems, checkGo("sdk/go", "./...")...)
	problems = append(problems, checkNpm([]string{"web/dashboard", "sdk/client", "sdk/widget", "sdk/react", "sdk/server"})...)
	sort.Strings(problems)
	if len(problems) > 0 {
		fmt.Fprintln(os.Stderr, "licence check (C-10) failed:")
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "  "+p)
		}
		os.Exit(1)
	}
}

func checkGo(dir, pkgs string) []string {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{.Path}}\t{{.Dir}}{{end}}", pkgs)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return []string{"go list in " + dir + ": " + err.Error()}
	}
	seen := map[string]bool{}
	var problems []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		path, mdir, ok := strings.Cut(sc.Text(), "\t")
		if !ok || seen[path] || strings.HasPrefix(path, "github.com/alternayte/parley") {
			continue
		}
		seen[path] = true
		name, allowed := classifyDir(mdir)
		if verbose {
			fmt.Printf("go  %-50s %s\n", path, name)
		}
		if !allowed {
			problems = append(problems, fmt.Sprintf("Go module %s: %s", path, name))
		}
	}
	return problems
}

func classifyDir(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "no module folder", false
	}
	for _, e := range entries {
		n := strings.ToUpper(e.Name())
		isLicence := strings.HasPrefix(n, "LICENSE") || strings.HasPrefix(n, "LICENCE") || strings.HasPrefix(n, "COPYING")
		if e.IsDir() || !isLicence {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		text := strings.Join(strings.Fields(string(raw)), " ")
		for _, r := range textRules {
			if r.re.MatchString(text) {
				return r.name, r.allowed
			}
		}
		return "a licence text that the check does not know (" + e.Name() + ")", false
	}
	return "no licence file", false
}

type pkgJSON struct {
	Name         string            `json:"name"`
	License      any               `json:"license"`
	Dependencies map[string]string `json:"dependencies"`
}

func readPkg(dir string) (*pkgJSON, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil, err
	}
	var p pkgJSON
	return &p, json.Unmarshal(raw, &p)
}

// resolve finds a dependency the way Node does: in node_modules of the folder and of each parent.
func resolve(from, dep string) string {
	if abs, err := filepath.Abs(from); err == nil {
		from = abs
	}
	for dir := from; ; dir = filepath.Dir(dir) {
		cand := filepath.Join(dir, "node_modules", dep)
		if _, err := os.Stat(filepath.Join(cand, "package.json")); err == nil {
			return cand
		}
		if dir == "." || dir == "/" || dir == filepath.Dir(dir) {
			return ""
		}
	}
}

func spdxOK(expr string) bool {
	expr = strings.Trim(strings.TrimSpace(expr), "()")
	if expr == "" {
		return false
	}
	for _, alt := range strings.Split(expr, " OR ") {
		all := true
		for _, part := range strings.Split(strings.Trim(alt, "() "), " AND ") {
			if !spdxAllowed.MatchString(strings.Trim(part, "() ")) {
				all = false
			}
		}
		if all {
			return true
		}
	}
	return false
}

func checkNpm(roots []string) []string {
	var problems []string
	seen := map[string]bool{}
	var walk func(dir string)
	walk = func(dir string) {
		p, err := readPkg(dir)
		if err != nil {
			problems = append(problems, "npm package in "+dir+": "+err.Error())
			return
		}
		for dep := range p.Dependencies {
			if strings.HasPrefix(dep, "@parley/") {
				continue
			}
			at := resolve(dir, dep)
			if real, err := filepath.EvalSymlinks(at); err == nil && at != "" {
				at = real // bun links packages; their own dependencies sit beside the real folder
			}
			if at == "" {
				problems = append(problems, "npm package "+dep+" (needed by "+dir+") is not installed; run bun install")
				continue
			}
			if seen[at] {
				continue
			}
			seen[at] = true
			dp, err := readPkg(at)
			if err != nil {
				problems = append(problems, "npm package "+dep+": "+err.Error())
				continue
			}
			lic, _ := dp.License.(string)
			if obj, ok := dp.License.(map[string]any); ok {
				lic, _ = obj["type"].(string)
			}
			if !spdxOK(lic) {
				if name, ok := classifyDir(at); ok {
					lic = name
				} else {
					problems = append(problems, fmt.Sprintf("npm package %s: %q", dp.Name, lic))
				}
			}
			if verbose {
				fmt.Printf("npm %-50s %s\n", dp.Name, lic)
			}
			walk(at)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	return problems
}
