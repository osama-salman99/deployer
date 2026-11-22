package authz

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The module's own path, so the guard can tell its packages from net/http.
const module = "github.com/osama-salman99/deployer"

// Whatever in net/http serves requests or registers routes. Outside this package none of
// it may be used: a route registered with it would declare no privilege.
var forbiddenHTTP = map[string]bool{
	"Handle": true, "HandleFunc": true, "ServeMux": true, "NewServeMux": true, "DefaultServeMux": true,
	"Server": true, "Serve": true, "ServeTLS": true, "ListenAndServe": true, "ListenAndServeTLS": true,
}

// Packages that serve HTTP some other way; tests may use httptest, the service may not.
var forbiddenImports = map[string]bool{
	"net/http/httptest": true, "net/http/cgi": true, "net/http/fcgi": true,
}

// violations lists every way one parsed file registers a route or serves HTTP behind the
// wrapper's back.
func violations(fset *token.FileSet, f *ast.File) []string {
	var out []string
	report := func(n ast.Node, what string) {
		out = append(out, fset.Position(n.Pos()).String()+": "+what)
	}
	httpName := "" // what net/http is called in this file
	internal := map[string]bool{}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch {
		case path == "net/http" && name == ".":
			report(imp, "dot-import of net/http")
		case path == "net/http":
			httpName = name
		case forbiddenImports[path]:
			report(imp, "imports "+path)
		case strings.HasPrefix(path, module+"/"):
			internal[name] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && httpName != "" && id.Name == httpName && forbiddenHTTP[n.Sel.Name] {
				report(n, "uses http."+n.Sel.Name)
			}
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				break
			}
			// A function of one of the module's own packages called Handle is a handler
			// being called (pi.Handle(w, r)), not a route being registered.
			if id, ok := sel.X.(*ast.Ident); ok && internal[id.Name] {
				break
			}
			if sel.Sel.Name == "HandleFunc" || (sel.Sel.Name == "Handle" && len(n.Args) == 2) {
				report(n, "registers a route with ."+sel.Sel.Name)
			}
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Handler" {
					report(n, "sets a server's Handler")
				}
			}
		}
		return true
	})
	return out
}

// Every route in Deploy goes through Mux, so it says who may use it. Nothing outside this
// package may register a route, build a ServeMux or start a server any other way.
func TestNoRouteBypassesTheWrapper(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found at %s: %v", root, err)
	}
	self := filepath.Join(root, "authz")
	fset := token.NewFileSet()
	var found []string
	scanned := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		scanned[filepath.ToSlash(rel)] = true
		if filepath.Dir(path) == self {
			return nil // the wrapper itself
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		found = append(found, violations(fset, f)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{"main.go", "web/server.go", "web/api.go"} {
		if !scanned[must] {
			t.Fatalf("%s was not scanned: the guard is looking in the wrong place", must)
		}
	}
	sort.Strings(found)
	for _, v := range found {
		t.Errorf("%s — register it with authz.Mux (Route, RouteRW or Public) instead", v)
	}
}

// The guard itself catches each way around it, and leaves alone what is not one.
func TestGuardCatchesEveryBypass(t *testing.T) {
	const bad = `package x

import (
	h "net/http"
	"net/http/httptest"
	"github.com/osama-salman99/deployer/pi"
)

func f(mux *h.ServeMux, srv *h.Server, other interface{ Handle(string, h.Handler) }) {
	h.HandleFunc("/a", nil)
	h.Handle("/b", nil)
	m := h.NewServeMux()
	m.HandleFunc("/c", nil)
	other.Handle("/d", nil)
	h.ListenAndServe(":1", nil)
	h.Serve(nil, nil)
	_ = h.DefaultServeMux
	_ = &h.Server{}
	srv.Handler = m
	_ = httptest.NewServer(nil)
	pi.Handle(nil, nil)
}
`
	want := []string{
		"imports net/http/httptest",
		"uses http.ServeMux", "uses http.Server",
		"uses http.HandleFunc", "registers a route with .HandleFunc",
		"uses http.Handle", "registers a route with .Handle",
		"uses http.NewServeMux", "registers a route with .HandleFunc",
		"registers a route with .Handle",
		"uses http.ListenAndServe", "uses http.Serve", "uses http.DefaultServeMux", "uses http.Server",
		"sets a server's Handler",
	}
	got := scan(t, bad)
	if !sameMultiset(got, want) {
		t.Fatalf("guard found:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}

	const dot = "package x\nimport . \"net/http\"\nfunc f() { HandleFunc(\"/\", nil) }\n"
	if got := scan(t, dot); len(got) == 0 || got[0] != "dot-import of net/http" {
		t.Fatalf("a dot-import of net/http went unnoticed: %v", got)
	}

	const good = `package x

import (
	"net/http"
	"github.com/osama-salman99/deployer/authz"
	"github.com/osama-salman99/deployer/pi"
)

func f(w http.ResponseWriter, r *http.Request) {
	m := authz.NewMux()
	m.Route("/a", authz.View, pi.Handle)
	pi.Handle(w, r)
	http.Error(w, "x", http.StatusNotFound)
	_ = http.HandlerFunc(pi.Handle)
}
`
	if got := scan(t, good); len(got) != 0 {
		t.Fatalf("guard flagged code that registers nothing: %v", got)
	}
}

func scan(t *testing.T, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, v := range violations(fset, f) {
		out = append(out, v[strings.Index(v, ": ")+2:])
	}
	return out
}

func sameMultiset(a, b []string) bool {
	a, b = append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	return strings.Join(a, "\n") == strings.Join(b, "\n")
}
