package repo

// A reader of the Go installer's tables from their source (tools/installer/internal: Go's internal rule keeps tests/
// from importing them): a package's package-level constants and variables, evaluated when they are literals, string
// concatenations, composite literals (a keyed one as a map of its fields, an unkeyed one as a list) and references to
// others, its own or an imported Loomatic package's. Anything else fails the test, never a silent guess: the repository
// tests that read the installer's tables (the Python's import of its engine) read them this way.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// goPackage is one parsed package: its package-level values, functions and the imports of each file.
type goPackage struct {
	dir       string
	values    map[string]ast.Expr
	functions map[string]*ast.FuncDecl
	imports   map[string]string // alias (or last element) -> repository-relative directory, Loomatic's only
	cache     map[string]any
}

var (
	goPackagesMu sync.Mutex
	goPackages   = map[string]*goPackage{}
)

// loadGoPackage parses the non-test Go files of rel (a repository-relative directory), once per test binary.
func loadGoPackage(t testing.TB, rel string) *goPackage {
	t.Helper()
	goPackagesMu.Lock()
	defer goPackagesMu.Unlock()
	if found, ok := goPackages[rel]; ok {
		return found
	}
	dir := filepath.Join(repoRoot(t), filepath.FromSlash(rel))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the Go package %s: %v", rel, err)
	}
	found := &goPackage{dir: rel, values: map[string]ast.Expr{}, functions: map[string]*ast.FuncDecl{},
		imports: map[string]string{}, cache: map[string]any{}}
	files := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s/%s: %v", rel, name, err)
		}
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			local, ok := strings.CutPrefix(path, "github.com/whirmill/loomatic/")
			if !ok {
				continue
			}
			alias := filepath.Base(local)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			found.imports[alias] = local
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Recv == nil {
					found.functions[declaration.Name.Name] = declaration
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Values) != len(value.Names) {
						continue
					}
					for index, name := range value.Names {
						found.values[name.Name] = value.Values[index]
					}
				}
			}
		}
	}
	goPackages[rel] = found
	return found
}

// value is the package-level name's value.
func (p *goPackage) value(t testing.TB, name string) any {
	t.Helper()
	if cached, ok := p.cache[name]; ok {
		return cached
	}
	expr, ok := p.values[name]
	if !ok {
		t.Fatalf("%s: no package-level value %s", p.dir, name)
	}
	result := p.eval(t, expr)
	p.cache[name] = result
	return result
}

// returned is the value of the one return statement of the package's function name (a function of no parameter
// whose body is that statement).
func (p *goPackage) returned(t testing.TB, name string) any {
	t.Helper()
	function, ok := p.functions[name]
	if !ok {
		t.Fatalf("%s: no function %s", p.dir, name)
	}
	if len(function.Body.List) != 1 {
		t.Fatalf("%s.%s: not one return statement", p.dir, name)
	}
	statement, ok := function.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(statement.Results) != 1 {
		t.Fatalf("%s.%s: not one return statement of one value", p.dir, name)
	}
	return p.eval(t, statement.Results[0])
}

func (p *goPackage) eval(t testing.TB, expr ast.Expr) any {
	t.Helper()
	switch expr := expr.(type) {
	case *ast.BasicLit:
		switch expr.Kind {
		case token.STRING:
			text, err := strconv.Unquote(expr.Value)
			if err != nil {
				t.Fatalf("%s: %v", p.dir, err)
			}
			return text
		case token.INT:
			number, err := strconv.ParseInt(strings.ReplaceAll(expr.Value, "_", ""), 0, 64)
			if err != nil {
				t.Fatalf("%s: %v", p.dir, err)
			}
			return number
		}
	case *ast.ParenExpr:
		return p.eval(t, expr.X)
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, leftOK := p.eval(t, expr.X).(string)
			right, rightOK := p.eval(t, expr.Y).(string)
			if leftOK && rightOK {
				return left + right
			}
		}
	case *ast.Ident:
		switch expr.Name {
		case "true":
			return true
		case "false":
			return false
		case "nil":
			return nil
		}
		return p.value(t, expr.Name)
	case *ast.SelectorExpr:
		if ident, ok := expr.X.(*ast.Ident); ok {
			if imported, ok := p.imports[ident.Name]; ok {
				return loadGoPackage(t, imported).value(t, expr.Sel.Name)
			}
		}
		if fields, ok := p.eval(t, expr.X).(map[string]any); ok {
			return fields[expr.Sel.Name]
		}
	case *ast.CompositeLit:
		if len(expr.Elts) > 0 {
			if _, keyed := expr.Elts[0].(*ast.KeyValueExpr); keyed {
				fields := map[string]any{}
				for _, element := range expr.Elts {
					pair := element.(*ast.KeyValueExpr)
					fields[p.key(t, expr, pair.Key)] = p.eval(t, pair.Value)
				}
				return fields
			}
		}
		items := []any{}
		for _, element := range expr.Elts {
			items = append(items, p.eval(t, element))
		}
		return items
	}
	t.Fatalf("%s: cannot evaluate %T at %v", p.dir, expr, expr.Pos())
	return nil
}

// key is a composite literal's key: a struct's field name, or a map's key (a literal or a constant).
func (p *goPackage) key(t testing.TB, literal *ast.CompositeLit, expr ast.Expr) string {
	t.Helper()
	_, isMap := literal.Type.(*ast.MapType)
	if ident, ok := expr.(*ast.Ident); ok && !isMap {
		return ident.Name
	}
	return fmt.Sprint(p.eval(t, expr))
}

// goString is p's package-level name, a string.
func goString(t testing.TB, p *goPackage, name string) string {
	t.Helper()
	text, ok := p.value(t, name).(string)
	if !ok {
		t.Fatalf("%s.%s is no string", p.dir, name)
	}
	return text
}

// goList is a value read as a list (an unkeyed composite literal).
func goList(t testing.TB, value any) []any {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("%v is no list", value)
	}
	return items
}

// goFields is a value read as a keyed composite literal.
func goFields(t testing.TB, value any) map[string]any {
	t.Helper()
	fields, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%v is no keyed composite literal", value)
	}
	return fields
}
