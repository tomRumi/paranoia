package looks_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy/looks"
)

// wakes are the causes whose alerts wake the deputy-owner. A new cause goes here or into looks.NoWake (its alerts come from the deputy-owner's own work).
var wakes = []string{"backup", "box", "card_slow", "ci", "engine", "host_memory", "host_units", "image_build", "image_program", "note_screen", "provider_limit", "readiness", "watchdog"}

// It reads the whole tree, so no change selects it by what it imports: ci/gates/alert-causes.sh runs it on every change.
//
// Every place that raises an alert names a cause that is in one of the two lists. A cause this test cannot read off the source fails it.
func TestEveryCauseSaysWhetherItWakes(t *testing.T) {
	fset := token.NewFileSet()
	consts := map[string]ast.Expr{} // "package.Name"
	type file struct {
		path string
		*ast.File
	}
	var files []file
	for _, dir := range []string{"pkg", "web", "cmd"} {
		err := filepath.WalkDir(filepath.Join("../../..", dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			files = append(files, file{path, f})
			for _, decl := range f.Decls {
				g, ok := decl.(*ast.GenDecl)
				if !ok || g.Tok != token.CONST {
					continue
				}
				for _, s := range g.Specs {
					v := s.(*ast.ValueSpec)
					for i, n := range v.Names {
						if i < len(v.Values) {
							consts[f.Name.Name+"."+n.Name] = v.Values[i]
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var value func(pkg string, e ast.Expr) (string, bool)
	value = func(pkg string, e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.Ident:
			if c, ok := consts[pkg+"."+x.Name]; ok {
				return value(pkg, c)
			}
		case *ast.SelectorExpr:
			if p, ok := x.X.(*ast.Ident); ok {
				name := p.Name
				if name == "deputyruns" {
					name = "runs"
				}
				if c, ok := consts[name+"."+x.Sel.Name]; ok {
					return value(name, c)
				}
			}
		}
		return "", false
	}
	// the argument of each raise that is the cause
	at := map[string]int{"Raise": 4, "RaiseAt": 3}
	seen := map[string]bool{}
	for _, f := range files {
		ast.Inspect(f.File, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit: // the causes pkg/ops.Watch raises with their own names
				if id, ok := x.Type.(*ast.Ident); !ok || id.Name != "Cause" || f.Name.Name != "ops" {
					return true
				}
				for _, el := range x.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok && kv.Key.(*ast.Ident).Name == "Name" {
						name, ok := value("ops", kv.Value)
						if !ok {
							t.Errorf("%s: the name of this cause cannot be read off the source", fset.Position(kv.Pos()))
						}
						seen[name] = true
					}
				}
			case *ast.CallExpr:
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				i, ok := at[sel.Sel.Name]
				if !ok || len(x.Args) <= i {
					return true
				}
				name, ok := value(f.Name.Name, x.Args[i])
				if id, is := x.Args[i].(*ast.Ident); !ok && is && id.Name == "cause" && strings.HasSuffix(f.path, "ops/watch.go") {
					return true // the Cause literals above
				}
				if !ok {
					t.Errorf("%s: the cause of this alert cannot be read off the source", fset.Position(x.Pos()))
					return true
				}
				seen[name] = true
			}
			return true
		})
	}
	for name := range seen {
		if slices.Contains(wakes, name) == slices.Contains(looks.NoWake, name) {
			t.Errorf("cause %q: say in exactly one of wakes (this file) and looks.NoWake whether its alerts wake the deputy-owner", name)
		}
	}
	for _, name := range append(slices.Clone(wakes), looks.NoWake...) {
		if !seen[name] {
			t.Errorf("cause %q is listed and nothing raises it", name)
		}
	}
}
