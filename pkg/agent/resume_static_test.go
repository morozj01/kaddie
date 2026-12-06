package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func parsePackage(t *testing.T) []*ast.File {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}

// checkStructs fails when a listed struct has a field outside its list.
func checkStructs(t *testing.T, allowed map[string][]string) {
	t.Helper()
	seen := map[string]bool{}
	for _, f := range parsePackage(t) {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, s := range gd.Specs {
				ts := s.(*ast.TypeSpec)
				st, ok := ts.Type.(*ast.StructType)
				want, listed := allowed[ts.Name.Name]
				if !ok || !listed {
					continue
				}
				seen[ts.Name.Name] = true
				var got []string
				for _, fld := range st.Fields.List {
					if len(fld.Names) == 0 {
						got = append(got, embeddedName(fld.Type))
					}
					for _, n := range fld.Names {
						got = append(got, n.Name)
					}
				}
				slices.Sort(got)
				w := slices.Sorted(slices.Values(want))
				if !slices.Equal(got, w) {
					t.Errorf("struct %s has fields %v, the checked list is %v: a new field may hold run state outside the records", ts.Name.Name, got, w)
				}
			}
		}
	}
	for name := range allowed {
		if !seen[name] {
			t.Errorf("struct %s is gone; update the check", name)
		}
	}
}

func embeddedName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return "?"
}

// checkPackageVars fails on a package-level variable holding a map, slice or
// channel, or built by make or new, that is not in allowed. A variable like
// that could carry state from one run, or attempt, to the next.
func checkPackageVars(t *testing.T, allowed []string) {
	t.Helper()
	for _, f := range parsePackage(t) {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, s := range gd.Specs {
				vs := s.(*ast.ValueSpec)
				mutable := isContainer(vs.Type)
				for _, v := range vs.Values {
					mutable = mutable || isContainer(v)
					if c, ok := v.(*ast.CompositeLit); ok {
						mutable = mutable || isContainer(c.Type)
					}
					if c, ok := v.(*ast.CallExpr); ok {
						if id, ok := c.Fun.(*ast.Ident); ok && (id.Name == "make" || id.Name == "new") {
							mutable = true
						}
					}
				}
				for _, n := range vs.Names {
					if mutable && n.Name != "_" && !slices.Contains(allowed, n.Name) {
						t.Errorf("package variable %s holds a map, slice or channel: run state must live in the records", n.Name)
					}
				}
			}
		}
	}
}

func isContainer(e ast.Expr) bool {
	switch e.(type) {
	case *ast.MapType, *ast.ArrayType, *ast.ChanType:
		return true
	}
	return false
}
