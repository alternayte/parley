// Package lint holds the parley-lint analyzers PRL001 to PRL004 (§9.5): they make the resolver the only way that a
// user's identity reaches a payload.
package lint

import (
	"go/ast"
	"go/types"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzers are PRL001 to PRL004.
var Analyzers = []*analysis.Analyzer{PRL001, PRL002, PRL003, PRL004}

// feature returns the feature name of a package path: "channels" for ".../internal/channels", else "".
func feature(path string) string {
	path = strings.TrimSuffix(path, "_test")
	i := strings.LastIndex(path, "/internal/")
	if i < 0 {
		if rest, ok := strings.CutPrefix(path, "internal/"); ok {
			return strings.Split(rest, "/")[0]
		}
		return ""
	}
	return strings.Split(path[i+len("/internal/"):], "/")[0]
}

// named reports whether t (or the type it points to) is the named type feature.name.
func named(t types.Type, feat, name string) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	return n.Obj().Name() == name && feature(n.Obj().Pkg().Path()) == feat
}

func isRef(t types.Type) bool { return named(t, "disclosure", "ParticipantRef") }

// contains reports whether a value of type t holds a value whose type matches, through fields, pointers,
// slices, arrays and maps.
func contains(t types.Type, match func(types.Type) bool) bool {
	seen := map[types.Type]bool{}
	var walk func(types.Type) bool
	walk = func(t types.Type) bool {
		t = types.Unalias(t)
		if seen[t] {
			return false
		}
		seen[t] = true
		if match(t) {
			return true
		}
		switch u := t.(type) {
		case *types.Named:
			return walk(u.Underlying())
		case *types.Pointer:
			return walk(u.Elem())
		case *types.Slice:
			return walk(u.Elem())
		case *types.Array:
			return walk(u.Elem())
		case *types.Map:
			return walk(u.Key()) || walk(u.Elem())
		case *types.Struct:
			for i := range u.NumFields() {
				if walk(u.Field(i).Type()) {
					return true
				}
			}
		}
		return false
	}
	return walk(t)
}

// PRL001: a payload type (marked with parleyPayload(), or reachable from one) has a field that can carry a user's
// identity without the resolver.
var PRL001 = &analysis.Analyzer{
	Name: "prl001",
	Doc:  "PRL001: payload types carry user references only as disclosure.ParticipantRef",
	Run:  runPRL001,
}

func hasMarker(t types.Type) bool {
	ms := types.NewMethodSet(types.NewPointer(t))
	for i := range ms.Len() {
		if ms.At(i).Obj().Name() == "parleyPayload" {
			return true
		}
	}
	return false
}

func isOpaque(t types.Type) bool {
	t = types.Unalias(t)
	if named(t, "", "") {
		return false
	}
	if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "encoding/json" && n.Obj().Name() == "RawMessage" {
		return true
	}
	if _, ok := t.Underlying().(*types.Interface); ok {
		return true
	}
	if m, ok := t.(*types.Map); ok {
		_, iface := types.Unalias(m.Elem()).Underlying().(*types.Interface)
		return iface
	}
	return false
}

func runPRL001(pass *analysis.Pass) (any, error) {
	for _, name := range pass.Pkg.Scope().Names() {
		tn, ok := pass.Pkg.Scope().Lookup(name).(*types.TypeName)
		if !ok || tn.IsAlias() || !hasMarker(tn.Type()) {
			continue
		}
		checkPayload(pass, tn, tn.Type(), tn.Name(), map[types.Type]bool{})
	}
	return nil, nil
}

func checkPayload(pass *analysis.Pass, root *types.TypeName, t types.Type, path string, seen map[types.Type]bool) {
	t = types.Unalias(t)
	if seen[t] || isRef(t) {
		return
	}
	seen[t] = true
	switch u := t.(type) {
	case *types.Named:
		checkPayload(pass, root, u.Underlying(), path, seen)
	case *types.Pointer:
		checkPayload(pass, root, u.Elem(), path, seen)
	case *types.Slice:
		checkPayload(pass, root, u.Elem(), path+"[]", seen)
	case *types.Array:
		checkPayload(pass, root, u.Elem(), path+"[]", seen)
	case *types.Map:
		checkPayload(pass, root, u.Elem(), path+"[]", seen)
	case *types.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			tag := reflect.StructTag(u.Tag(i)).Get("parley")
			if !f.Exported() && !f.Embedded() {
				continue
			}
			if reflect.StructTag(u.Tag(i)).Get("json") == "-" {
				continue
			}
			fp := path + "." + f.Name()
			ft := f.Type()
			switch {
			case isRef(ft):
				continue
			case named(ft, "users", "User") || named(ft, "disclosure", "Profile"):
				pass.Reportf(root.Pos(), "PRL001: %s is a %s: render it with the resolver as a disclosure.ParticipantRef", fp, types.TypeString(ft, nil))
				continue
			case named(ft, "ids", "UserID") || isUserIDSlice(ft):
				if tag != "recipient" {
					pass.Reportf(root.Pos(), "PRL001: %s is a user ID: use a disclosure.ParticipantRef, or tag the receiving user with parley:\"recipient\"", fp)
				}
				continue
			case isOpaque(ft):
				if tag != "opaque" {
					pass.Reportf(root.Pos(), "PRL001: %s has type %s: give it a concrete type, or tag customer data with parley:\"opaque\"", fp, types.TypeString(ft, nil))
				}
				continue
			}
			checkPayload(pass, root, ft, fp, seen)
		}
	}
}

func isUserIDSlice(t types.Type) bool {
	if s, ok := types.Unalias(t).(*types.Slice); ok {
		return named(s.Elem(), "ids", "UserID")
	}
	return false
}

// isRefDirect reports whether t is ParticipantRef, a pointer to it, or a slice of it: a type that reflection can
// fill with a made-up reference. Reflection on a type that only holds one (the OpenAPI schema of an event) is fine.
func isRefDirect(t types.Type) bool {
	if s, ok := types.Unalias(t).(*types.Slice); ok {
		t = s.Elem()
	}
	return isRef(t)
}

// PRL002: code outside internal/disclosure makes a ParticipantRef through unsafe or reflection.
var PRL002 = &analysis.Analyzer{
	Name:     "prl002",
	Doc:      "PRL002: only internal/disclosure makes a disclosure.ParticipantRef",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      runPRL002,
}

func runPRL002(pass *analysis.Pass) (any, error) {
	if feature(pass.Pkg.Path()) == "disclosure" {
		return nil, nil
	}
	ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	ins.Preorder([]ast.Node{(*ast.CallExpr)(nil), (*ast.IndexExpr)(nil)}, func(n ast.Node) {
		if ix, ok := n.(*ast.IndexExpr); ok { // reflect.TypeFor[disclosure.ParticipantRef]
			if fn := typeutil.StaticCallee(pass.TypesInfo, &ast.CallExpr{Fun: ix}); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "reflect" {
				if tv, ok := pass.TypesInfo.Types[ix.Index]; ok && isRefDirect(tv.Type) {
					pass.Reportf(n.Pos(), "PRL002: reflection on disclosure.ParticipantRef outside internal/disclosure")
				}
			}
			return
		}
		call := n.(*ast.CallExpr)
		if tv, ok := pass.TypesInfo.Types[call.Fun]; ok && tv.IsType() {
			if len(call.Args) == 1 && contains(tv.Type, isRef) {
				if at, ok := pass.TypesInfo.Types[call.Args[0]]; ok && types.Identical(at.Type, types.Typ[types.UnsafePointer]) {
					pass.Reportf(call.Pos(), "PRL002: unsafe conversion to disclosure.ParticipantRef outside internal/disclosure")
				}
			}
			return
		}
		fn := typeutil.Callee(pass.TypesInfo, call)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "reflect" {
			return
		}
		if inst, ok := pass.TypesInfo.Instances[calleeIdent(call.Fun)]; ok {
			for i := range inst.TypeArgs.Len() {
				if isRefDirect(inst.TypeArgs.At(i)) {
					pass.Reportf(call.Pos(), "PRL002: reflection on disclosure.ParticipantRef outside internal/disclosure")
					return
				}
			}
		}
		for _, a := range call.Args {
			if tv, ok := pass.TypesInfo.Types[a]; ok && isRefDirect(tv.Type) {
				pass.Reportf(call.Pos(), "PRL002: reflection on disclosure.ParticipantRef outside internal/disclosure")
				return
			}
		}
	})
	return nil, nil
}

func calleeIdent(e ast.Expr) *ast.Ident {
	switch f := e.(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	case *ast.IndexExpr:
		return calleeIdent(f.X)
	case *ast.IndexListExpr:
		return calleeIdent(f.X)
	}
	return nil
}

// PRL003: code outside the identity packages reads the name, image, email or custom data of a user.
var PRL003 = &analysis.Analyzer{
	Name:     "prl003",
	Doc:      "PRL003: only users, channels, disclosure, delivery and privacy read identity fields",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      runPRL003,
}

var identityFields = []string{"Name", "Image", "Email", "Custom"}

// prl003Allowed lists the fields that each package may read. channels builds disclosure.Profile from users.User but
// never reads the email: the resolver loads it (D-141).
var prl003Allowed = map[string][]string{
	"users": identityFields, "disclosure": identityFields, "delivery": identityFields, "privacy": identityFields,
	"channels": {"Name", "Image", "Custom"},
}

func runPRL003(pass *analysis.Pass) (any, error) {
	allowed := prl003Allowed[feature(pass.Pkg.Path())]
	ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	ins.Preorder([]ast.Node{(*ast.SelectorExpr)(nil)}, func(n ast.Node) {
		sel := n.(*ast.SelectorExpr)
		if !slices.Contains(identityFields, sel.Sel.Name) || slices.Contains(allowed, sel.Sel.Name) {
			return
		}
		s, ok := pass.TypesInfo.Selections[sel]
		if !ok || s.Kind() != types.FieldVal {
			return
		}
		if named(s.Recv(), "users", "User") || named(s.Recv(), "disclosure", "Profile") {
			pass.Reportf(sel.Sel.Pos(), "PRL003: %s of a %s read outside the identity packages: use the resolver",
				sel.Sel.Name, types.TypeString(s.Recv(), nil))
		}
	})
	return nil, nil
}

// PRL004: a JSON encode of a value that holds a ParticipantRef outside the packages that render payloads.
var PRL004 = &analysis.Analyzer{
	Name:     "prl004",
	Doc:      "PRL004: only the rendering packages encode values that hold a disclosure.ParticipantRef",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      runPRL004,
}

var prl004Allowed = []string{"disclosure", "render", "realtime", "delivery", "timeline", "messages", "records", "app"}

func runPRL004(pass *analysis.Pass) (any, error) {
	if slices.Contains(prl004Allowed, feature(pass.Pkg.Path())) {
		return nil, nil
	}
	ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	ins.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node) {
		call := n.(*ast.CallExpr)
		fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
		if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "encoding/json" {
			return
		}
		switch fn.Name() {
		case "Marshal", "MarshalIndent", "Encode":
		default:
			return
		}
		if len(call.Args) == 0 {
			return
		}
		if tv, ok := pass.TypesInfo.Types[call.Args[0]]; ok && contains(tv.Type, isRef) {
			pass.Reportf(call.Pos(), "PRL004: JSON encode of a value that holds a disclosure.ParticipantRef outside the rendering packages")
		}
	})
	return nil, nil
}
