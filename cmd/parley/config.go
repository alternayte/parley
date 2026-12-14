package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// readConfigFile reads parley.yaml (or JSON) and returns the body of the plan and apply routes.
func readConfigFile(path string) (json.RawMessage, error) {
	var raw []byte
	var err error
	if path == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, usageErr("read %s: %v", path, err)
	}
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, usageErr("%s is not valid YAML: %v", path, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	if doc, err = expandRefs(doc, filepath.Dir(path)); err != nil {
		return nil, usageErr("%s: %v", path, err)
	}
	body, err := json.Marshal(map[string]any{"config": doc})
	if err != nil {
		return nil, usageErr("%s has a value that JSON cannot hold: %v", path, err)
	}
	return body, nil
}

// planOrApply runs parley plan and parley apply. apply with --dry-run is a plan.
func planOrApply(apply bool) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		o, err := parseOpts(args, "file", "f")
		if err != nil {
			return err
		}
		path := o.flags["file"]
		if path == "" {
			path = o.flags["f"]
		}
		if path == "" {
			path = "parley.yaml"
		}
		body, err := readConfigFile(path)
		if err != nil {
			return err
		}
		r, err := openRemote(o)
		if err != nil {
			return err
		}
		route := "/v1/config/plan"
		if apply && !o.bools["dry-run"] {
			route = "/v1/config/apply"
		}
		out, err := r.do(ctx, o, request{Method: http.MethodPost, URL: r.ctx.URL + route, Body: body, needApp: true}, false)
		if err != nil {
			return err
		}
		if o.bools["json"] {
			print(o, out)
			return nil
		}
		var res struct {
			Changes []struct {
				Kind, Name, Action string
				Fields             []string
			}
			Secrets map[string]string
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return &exitError{code: exitServer, msg: "the answer is not JSON"}
		}
		if len(res.Changes) == 0 {
			fmt.Println("no changes")
			return nil
		}
		for _, c := range res.Changes {
			line := fmt.Sprintf("%-7s %-15s %s", c.Action, c.Kind, c.Name)
			if len(c.Fields) > 0 {
				line += "  (" + strings.Join(c.Fields, ", ") + ")"
			}
			fmt.Println(line)
		}
		if !apply || o.bools["dry-run"] {
			fmt.Printf("%d changes; parley apply makes them\n", len(res.Changes))
		}
		for name, secret := range res.Secrets {
			fmt.Printf("secret of %s (shown once): %s\n", name, secret)
		}
		return nil
	}
}

// exportCmd writes the configuration of an app as YAML.
func exportCmd(ctx context.Context, args []string) error {
	o, err := parseOpts(args, "out", "o")
	if err != nil {
		return err
	}
	r, err := openRemote(o)
	if err != nil {
		return err
	}
	out, err := r.do(ctx, o, request{Method: http.MethodGet, URL: r.ctx.URL + "/v1/config/export", needApp: true}, false)
	if err != nil {
		return err
	}
	var res struct {
		Config any `json:"config"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return &exitError{code: exitServer, msg: "the answer is not JSON"}
	}
	var text []byte
	if o.bools["json"] {
		text, _ = json.MarshalIndent(res.Config, "", "  ")
		text = append(text, '\n')
	} else if text, err = yaml.Marshal(res.Config); err != nil {
		return err
	}
	dest := o.flags["out"]
	if dest == "" {
		dest = o.flags["o"]
	}
	if dest == "" || dest == "-" {
		_, err = os.Stdout.Write(text)
		return err
	}
	return os.WriteFile(dest, text, 0o644)
}

var (
	envRef  = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
	fileRef = regexp.MustCompile(`^\$\{file:([^}]+)\}$`)
)

// expandRefs replaces every string value that is exactly ${NAME} with the environment variable NAME, and every
// value ${file:PATH} with the content of the file (a relative PATH starts at dir), so that a parley.yaml file in a
// repository holds no credentials.
func expandRefs(v any, dir string) (any, error) {
	switch x := v.(type) {
	case string:
		if m := fileRef.FindStringSubmatch(x); m != nil {
			p := m[1]
			if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", m[1], err)
			}
			return string(b), nil
		}
		m := envRef.FindStringSubmatch(x)
		if m == nil {
			return x, nil
		}
		val, ok := os.LookupEnv(m[1])
		if !ok {
			return nil, fmt.Errorf("the environment variable %s is not set", m[1])
		}
		return val, nil
	case map[string]any:
		for k, e := range x {
			r, err := expandRefs(e, dir)
			if err != nil {
				return nil, err
			}
			x[k] = r
		}
		return x, nil
	case []any:
		for i, e := range x {
			r, err := expandRefs(e, dir)
			if err != nil {
				return nil, err
			}
			x[i] = r
		}
		return x, nil
	default:
		return v, nil
	}
}
