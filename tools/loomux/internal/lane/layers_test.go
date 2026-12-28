package lane

// The lane tests' layers (#458): an engine test that waits (stillRunning, time.Sleep, waitUntil, a timer, a ran's wait,
// or a wait, watch or send --foreground it runs) runs on virtual time (eachBackendVirtual) or says why it waits in real
// time (realTime, osTest), never both; and (#458 P3, the LANE_TEST_LAYER gate of testlayer_test.go) a test that reaches
// an OS call starts with its gate: osTest, or (no engine) its process fixture, as its first statement. Read from
// the package's own test files: each Test's calls are followed through the package's test helpers (a method call
// through a variable of a known type to that type's method, a promoted one through the types it embeds, none for a
// call of a function-valued field, else to every test method of that name); an eachBackendVirtual body is on virtual
// time and not followed further. Limits: names are scoped per function, not per block (a local declared anywhere in a
// function hides a helper of that name in all of it), an engine command counts as a wait only with literal words (a
// command line built at run time is not seen), and product code is not followed (a test whose OS calls are all in
// lane's own code is pure: it runs in both layers).

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// testCallGraph is the package's test functions: each one's calls, and the package calls it makes.
type testCallGraph struct {
	funcs   map[string]*testFunc
	methods map[string][]string // a method name -> the keys of the test methods so named
	structs map[string]*testStruct
	tests   []string
}

// testStruct is a struct type of the test files: its fields by name and the types it embeds.
type testStruct struct {
	fields   map[string]bool
	embedded []string
}

type testFunc struct {
	calls   map[string]bool // keys: a function's name, (Type).method, or .method when the receiver is unknown
	bubbled map[string]bool // the calls in its eachBackendVirtual bodies
	virtual bool            // it calls eachBackendVirtual
	marked  bool            // its body's first statement is a marker's call (realTimeMarkers)
	osFirst bool            // that first statement is osTest's call
	first   string          // the function its first statement (t.Helper apart) calls, x := f(t) included
}

// waitKeys are the real-time waits: a ran's stillRunning and wait, waitUntil, the time package's sleeps and timers,
// and engineWait (a wait, a watch or a foreground send run by the engine: its --timeout-min is lane's own wait).
var waitKeys = []string{"(ran).stillRunning", "(ran).wait", "waitUntil", "time.Sleep", "time.After", "time.NewTimer",
	"time.NewTicker", "time.Tick", engineWait}

// engineWait stands for a wait, watch or send --foreground the engine runs (e.run or e.background).
const engineWait = "lane wait, watch or send --foreground"

// engineWaits is whether call, an engine's run or background, runs lane's own wait: a wait, a watch, a listener
// (subscribe) or a foreground send (its first argument a literal, --foreground among the literal others).
func engineWaits(call *ast.CallExpr) bool {
	var words []string
	for _, arg := range call.Args {
		if literal, ok := arg.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			words = append(words, strings.Trim(literal.Value, "`\""))
		}
	}
	if len(words) == 0 || len(call.Args) == 0 {
		return false
	}
	if first, ok := call.Args[0].(*ast.BasicLit); !ok || strings.Trim(first.Value, "`\"") != words[0] {
		return false
	}
	switch words[0] {
	case "wait", "watch", "subscribe", "rewake":
		return true
	case "send":
		return slices.Contains(words, "--foreground")
	}
	return false
}

// bubbles run their body in a synctest bubble.
var bubbles = map[string]bool{"eachBackendVirtual": true, "eachBackendInBubble": true}

// virtualOnly are the helpers that wait only on a virtual engine's clock: not followed.
var virtualOnly = map[string]bool{"(engine).step": true}

// realTimeMarkers say why an engine test waits in real time.
var realTimeMarkers = []string{"realTime", "osTest"}

func readTestCallGraph(t *testing.T, dir string) *testCallGraph {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no test files in %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var decls []*ast.FuncDecl
	imports := map[string]bool{}
	results := map[string]string{} // a function's name or (Type).method -> its first result's named type
	structs := map[string]*testStruct{}
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			name := strings.Trim(spec.Path.Value, `"`)
			name = name[strings.LastIndex(name, "/")+1:]
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imports[name] = true
		}
		for _, decl := range file.Decls {
			if d, ok := decl.(*ast.GenDecl); ok && d.Tok == token.TYPE {
				for _, spec := range d.Specs {
					spec := spec.(*ast.TypeSpec)
					if fields, ok := spec.Type.(*ast.StructType); ok {
						info := &testStruct{fields: map[string]bool{}}
						for _, field := range fields.Fields.List {
							for _, name := range field.Names {
								info.fields[name.Name] = true
							}
							if field.Names == nil {
								info.embedded = append(info.embedded, typeName(field.Type))
							}
						}
						structs[spec.Name.Name] = info
					}
				}
			}
			if d, ok := decl.(*ast.FuncDecl); ok && d.Body != nil {
				decls = append(decls, d)
				if d.Type.Results != nil && len(d.Type.Results.List) > 0 {
					key := d.Name.Name
					if d.Recv != nil {
						key = "(" + typeName(d.Recv.List[0].Type) + ")." + key
					}
					results[key] = typeName(d.Type.Results.List[0].Type)
				}
			}
		}
	}
	g := &testCallGraph{funcs: map[string]*testFunc{}, methods: map[string][]string{}, structs: structs}
	for _, d := range decls {
		key := d.Name.Name
		if d.Recv != nil {
			key = "(" + typeName(d.Recv.List[0].Type) + ")." + d.Name.Name
			g.methods[d.Name.Name] = append(g.methods[d.Name.Name], key)
		} else if strings.HasPrefix(key, "Test") && key != "TestMain" {
			g.tests = append(g.tests, key)
		}
		f := &testFunc{calls: map[string]bool{}, bubbled: map[string]bool{}}
		g.funcs[key] = f
		vars := map[string]string{} // a local name -> its named type
		locals := map[string]bool{} // the names declared here (parameters, :=, var, range): no function of the package
		fields := func(list *ast.FieldList) {
			if list == nil {
				return
			}
			for _, field := range list.List {
				for _, name := range field.Names {
					locals[name.Name] = true
					delete(vars, name.Name) // a name declared again: its earlier type no longer holds
					if named := typeName(field.Type); named != "" {
						vars[name.Name] = named
					}
				}
			}
		}
		declare := func(exprs ...ast.Expr) {
			for _, expr := range exprs {
				if id, ok := expr.(*ast.Ident); ok {
					locals[id.Name] = true
					delete(vars, id.Name) // its type, if known, is set again below
				}
			}
		}
		fields(d.Recv)
		fields(d.Type.Params)
		into, inBubble := f.calls, false
		var visit func(ast.Node) bool
		visit = func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				fields(x.Type.Params)
			case *ast.ValueSpec:
				for _, name := range x.Names {
					locals[name.Name] = true
					delete(vars, name.Name)
					if named := typeName(x.Type); named != "" {
						vars[name.Name] = named
					}
				}
			case *ast.RangeStmt:
				if x.Tok == token.DEFINE {
					declare(x.Key, x.Value)
				}
			case *ast.AssignStmt:
				if x.Tok == token.DEFINE {
					declare(x.Lhs...)
				}
				if len(x.Lhs) >= 1 && len(x.Rhs) == 1 {
					if id, ok := x.Lhs[0].(*ast.Ident); ok {
						rhs := x.Rhs[0]
						if unary, ok := rhs.(*ast.UnaryExpr); ok {
							rhs = unary.X
						}
						switch r := rhs.(type) {
						case *ast.CallExpr:
							switch callee := r.Fun.(type) {
							case *ast.Ident:
								if results[callee.Name] != "" {
									vars[id.Name] = results[callee.Name]
								}
							case *ast.SelectorExpr: // a method of a variable of a known type
								if receiver, ok := callee.X.(*ast.Ident); ok && vars[receiver.Name] != "" {
									if named := results["("+vars[receiver.Name]+")."+callee.Sel.Name]; named != "" {
										vars[id.Name] = named
									}
								}
							}
						case *ast.CompositeLit:
							if named := typeName(r.Type); named != "" {
								vars[id.Name] = named
							}
						}
					}
				}
			case *ast.CallExpr:
				if callee, ok := x.Fun.(*ast.Ident); ok && bubbles[callee.Name] && !inBubble {
					f.virtual = true // its body is on virtual time: its calls apart
					into, inBubble = f.bubbled, true
					for _, arg := range x.Args {
						ast.Inspect(arg, visit)
					}
					into, inBubble = f.calls, false
					return false
				}
				if selector, ok := x.Fun.(*ast.SelectorExpr); ok {
					if receiver, ok := selector.X.(*ast.Ident); ok {
						switch {
						case vars[receiver.Name] != "":
							into["("+vars[receiver.Name]+")."+selector.Sel.Name] = true
							if vars[receiver.Name] == "engine" && (selector.Sel.Name == "run" ||
								selector.Sel.Name == "background") && engineWaits(x) {
								into[engineWait] = true
							}
						case imports[receiver.Name]:
							into[receiver.Name+"."+selector.Sel.Name] = true
							if receiver.Name == "os" && writesAnExecutable(selector.Sel.Name, x.Args) {
								into[executableFile] = true
							}
						default:
							into["."+selector.Sel.Name] = true
						}
					} else {
						into["."+selector.Sel.Name] = true
					}
				}
			case *ast.Ident: // a call, or a function passed as a value (eachBackend's body, a helper)
				if !locals[x.Name] {
					into[x.Name] = true
				}
			}
			return true
		}
		ast.Inspect(d.Body, visit)
		body := d.Body.List
		if len(body) > 0 && simpleCall(exprOf(body[0])) == "t.Helper()" {
			body = body[1:]
		}
		if len(body) > 0 {
			var first ast.Expr
			switch statement := body[0].(type) {
			case *ast.ExprStmt:
				first = statement.X
			case *ast.AssignStmt:
				if len(statement.Rhs) == 1 {
					first = statement.Rhs[0]
				}
			case *ast.ReturnStmt: // a helper that returns its fixture
				if len(statement.Results) >= 1 {
					first = statement.Results[0]
				}
			}
			if call, ok := first.(*ast.CallExpr); ok {
				if callee, ok := call.Fun.(*ast.Ident); ok {
					_, statement := body[0].(*ast.ExprStmt)
					f.marked = statement && slices.Contains(realTimeMarkers, callee.Name)
					f.osFirst = statement && callee.Name == "osTest"
					f.first = callee.Name
				}
			}
		}
	}
	return g
}

// typeName is a type expression's named type ("" for any other).
func typeName(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.StarExpr:
		return typeName(x.X)
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr:
		return typeName(x.X)
	}
	return ""
}

// reach is every key test reaches through the package's test helpers, an eachBackendVirtual body excepted.
func (g *testCallGraph) reach(test string) map[string]bool { return g.reachFrom(test, false, nil) }

// reachFrom is every key from reaches; bubbled: its eachBackendVirtual bodies' too; stop: keys not followed.
func (g *testCallGraph) reachFrom(from string, bubbled bool, stop map[string]bool) map[string]bool {
	test := from
	reached := map[string]bool{}
	stack := []string{test}
	for len(stack) > 0 {
		key := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if reached[key] || virtualOnly[key] {
			continue
		}
		reached[key] = true
		f := g.funcs[key]
		if f == nil || stop[key] {
			continue
		}
		if f.virtual {
			reached["eachBackendVirtual"] = true
		}
		calls := f.calls
		if bubbled {
			calls = map[string]bool{}
			for call := range f.calls {
				calls[call] = true
			}
			for call := range f.bubbled {
				calls[call] = true
			}
		}
		for call := range calls {
			switch {
			case g.funcs[call] != nil:
				stack = append(stack, call)
			case strings.HasPrefix(call, "(") && strings.Contains(call, ")."):
				stack = append(stack, g.resolve(call[1:strings.Index(call, ").")], call[strings.Index(call, ").")+2:])...)
			case strings.HasPrefix(call, "."):
				stack = append(stack, g.methods[call[1:]]...)
			default:
				reached[call] = true
			}
		}
	}
	return reached
}

// resolve is the test methods a call of method on a value of type typ may run: its own, else none for a field of a
// struct of the test files (a function value: the closures it holds are their assigners' calls), else those its
// embedded types resolve to, else every test method of that name (a type of another package, or one unknown).
func (g *testCallGraph) resolve(typ, method string) []string {
	key := "(" + typ + ")." + method
	if g.funcs[key] != nil {
		return []string{key}
	}
	if info := g.structs[typ]; info != nil {
		if info.fields[method] {
			return nil
		}
		var found []string
		for _, embedded := range info.embedded {
			if g.structs[embedded] != nil && embedded != typ {
				found = append(found, g.resolve(embedded, method)...)
			}
		}
		if len(found) > 0 || len(info.embedded) == 0 {
			return found
		}
	}
	return g.methods[method]
}

// realTimeEngineTests are the tests that reach the engine (newEngine) and a real-time wait outside a bubble, with no
// marker: each with the waits it reaches.
func (g *testCallGraph) realTimeEngineTests() map[string][]string {
	found := map[string][]string{}
	for _, test := range g.tests {
		reached := g.reach(test)
		if !(reached["newEngine"] || reached["eachBackendVirtual"]) || reachesAny(reached, realTimeMarkers) {
			continue
		}
		var waits []string
		for _, wait := range waitKeys {
			if reached[wait] {
				waits = append(waits, wait)
			}
		}
		if len(waits) > 0 {
			found[test] = waits
		}
	}
	return found
}

// osCalls start, signal or lock real processes, open a kernel pseudo-terminal, or write a script (an executable file)
// for lane to run.
var osCalls = []string{"writeScript", "exec.Command", "exec.CommandContext", "os.StartProcess", "syscall.ForkExec",
	"syscall.Kill", "syscall.Flock", "unix.Kill", "pty.Open", executableFile}

// executableFile stands for an os.WriteFile or os.OpenFile whose literal mode has an execute bit: a script written by
// hand, as writeScript does. Not os.Chmod: the tests chmod directories back to 0o755 (an execute bit, no script).
const executableFile = "an executable file written (os.WriteFile or os.OpenFile)"

// writesAnExecutable is whether the os function called with args sets a literal mode with an execute bit.
func writesAnExecutable(function string, args []ast.Expr) bool {
	at := map[string]int{"WriteFile": 2, "OpenFile": 2}
	index, ok := at[function]
	if !ok || len(args) <= index {
		return false
	}
	literal, ok := args[index].(*ast.BasicLit)
	if !ok || literal.Kind != token.INT {
		return false
	}
	mode, err := strconv.ParseUint(literal.Value, 0, 32)
	return err == nil && mode&0o111 != 0
}

// unmarkedOSTests are the tests that reach osCalls (newEngine's own claude stub apart), on virtual time or not, without
// a gate as their first statement: osTest, or (a test that starts no engine) a fixture constructor, whose own gate puts
// the test in the os layer before anything runs. Any other test that reaches an OS call, a fixture's methods included,
// is an OS contract run on the real clock (a child's wait is a system call: a bubble's clock would stop) that would
// start, in the logic layer, what comes before its gate: a late osTest, one in a subtest, OS work before a fixture, or
// a fixture only in a subtest.
func (g *testCallGraph) unmarkedOSTests() []string {
	stop := map[string]bool{"newEngine": true}
	var found []string
	for _, test := range g.tests {
		f := g.funcs[test]
		if f.osFirst || (g.fixtureFirst(test) && !engineTest(g.reachFrom(test, true, nil))) {
			continue
		}
		if reachesAny(g.reachFrom(test, true, stop), osCalls) {
			found = append(found, test)
		}
	}
	sort.Strings(found)
	return found
}

// fixtureFirst is whether key's first statement starts a process fixture: it calls a fixture constructor, osTest, or a
// helper whose own first statement does (newRemoteRex's newRexSub, whose first is newRexFixture).
func (g *testCallGraph) fixtureFirst(key string) bool {
	for range 32 { // a chain of helpers, never a cycle
		f := g.funcs[key]
		if f == nil || f.first == "" {
			return false
		}
		if slices.Contains(fixtureConstructors, f.first) || f.first == "osTest" {
			return true
		}
		key = f.first
	}
	return false
}

// exprOf is a statement's expression (nil for any other statement).
func exprOf(statement ast.Stmt) ast.Expr {
	if expression, ok := statement.(*ast.ExprStmt); ok {
		return expression.X
	}
	return nil
}

// engineTest is whether a test reaching everything starts the in-process engine.
func engineTest(everything map[string]bool) bool {
	return everything["newEngine"] || everything["eachBackendVirtual"]
}

// engineBesideAFixture are the tests that start the engine and a process fixture with no marker: the engine's gate
// would skip such a test in the os layer if it came first, the fixture's in the logic layer (in neither).
func (g *testCallGraph) engineBesideAFixture() []string {
	var found []string
	for _, test := range g.tests {
		if everything := g.reachFrom(test, true, nil); engineTest(everything) &&
			reachesAny(everything, fixtureConstructors) && !reachesAny(everything, realTimeMarkers) {
			found = append(found, test)
		}
	}
	sort.Strings(found)
	return found
}

// markerNotFirst are the engine tests that reach a marker that is not their body's first statement: the engine's gate
// would skip them in the os layer before the marker gated them there.
func (g *testCallGraph) markerNotFirst() []string {
	var found []string
	for _, test := range g.tests {
		if everything := g.reachFrom(test, true, nil); engineTest(everything) &&
			reachesAny(everything, realTimeMarkers) && !g.funcs[test].marked {
			found = append(found, test)
		}
	}
	sort.Strings(found)
	return found
}

// layerOf is the layer test runs in: os (its first statement a marker, or a fixture it reaches), logic (the engine it
// starts, unmarked) or "" (a pure test: both). A test whose gates are only in its subtests runs in both too, as its
// subtests' layers say; the rules above keep every test's own gate unambiguous.
func (g *testCallGraph) layerOf(test string) string {
	everything := g.reachFrom(test, true, nil)
	switch {
	case g.funcs[test].marked || reachesAny(everything, fixtureConstructors):
		return osLayer
	case engineTest(everything):
		return logicLayer
	}
	return ""
}

// markedInABubble are the tests that run a body in a bubble and carry a real-time marker too: one or the other.
func (g *testCallGraph) markedInABubble() []string {
	var found []string
	for _, test := range g.tests {
		if everything := g.reachFrom(test, true, nil); everything["eachBackendVirtual"] &&
			reachesAny(everything, realTimeMarkers) {
			found = append(found, test)
		}
	}
	sort.Strings(found)
	return found
}

func reachesAny(set map[string]bool, keys []string) bool {
	for _, key := range keys {
		if set[key] {
			return true
		}
	}
	return false
}

func TestEveryEngineTestThatWaitsIsOnVirtualTimeOrSaysWhyNot(t *testing.T) {
	g := readTestCallGraph(t, ".")
	found := g.realTimeEngineTests()
	var names []string
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Errorf("%s runs the engine and waits in real time (%s): put its body under eachBackendVirtual, or mark it "+
			"realTime(t, why) or osTest(t, why)", name, strings.Join(found[name], ", "))
	}
	for _, name := range g.markedInABubble() {
		t.Errorf("%s runs in a bubble and carries realTime or osTest: one or the other", name)
	}
}

// TestEveryTestReachingTheOSWithoutAFixtureSaysSo keeps the layers apart (testlayer_test.go): a test that reaches an
// OS call (a child, a signal, a lock, a script) outside a process fixture carries osTest, so the logic layer starts
// none of its own; an engine beside a fixture, or after a marker, would run in neither layer.
func TestEveryTestReachingTheOSWithoutAFixtureSaysSo(t *testing.T) {
	g := readTestCallGraph(t, ".")
	for _, name := range g.unmarkedOSTests() {
		t.Errorf("%s reaches real processes (a child, a signal, a lock, a pseudo-terminal or a script it wrote) "+
			"without a gate first: make osTest(t, why) (or, with no engine, its process fixture) its first statement, "+
			"on the real clock and in the os layer", name)
	}
	for _, name := range g.engineBesideAFixture() {
		t.Errorf("%s starts the engine beside a process fixture: mark it osTest(t, why) or realTime(t, why), its first "+
			"statement (else it runs in neither layer)", name)
	}
	for _, name := range g.markerNotFirst() {
		t.Errorf("%s starts the engine and calls realTime or osTest after its first statement: make the marker its "+
			"first statement (else the engine's gate skips it in the os layer)", name)
	}
	layers := map[string]int{}
	for _, test := range g.tests {
		layers[g.layerOf(test)]++
	}
	t.Logf("tests per layer: %d logic, %d os, %d pure (both)", layers[logicLayer], layers[osLayer], layers[""])
}

// engineEntries start the in-process engine: each is gated by inEngineLayer first.
var engineEntries = []string{"newEngine", "eachBackend", "eachBackendInBubble"}

// TestEachFixtureAndEngineStartsWithItsLayersGate: each of fixtureConstructors is a test function whose first
// statement (after t.Helper) is inOSLayer(t), so a fixture's test runs in the os layer before the fixture starts
// anything, and each of engineEntries starts with inEngineLayer(t).
func TestEachFixtureAndEngineStartsWithItsLayersGate(t *testing.T) {
	want := map[string]string{}
	for _, name := range fixtureConstructors {
		want[name] = "inOSLayer(t)"
	}
	for _, name := range engineEntries {
		want[name] = "inEngineLayer(t)"
	}
	fset := token.NewFileSet()
	paths, err := filepath.Glob("*_test.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no test files: %v", err)
	}
	gated := map[string]bool{}
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok || d.Recv != nil || d.Body == nil || want[d.Name.Name] == "" {
				continue
			}
			gated[d.Name.Name] = false
			for _, statement := range d.Body.List {
				call, ok := statement.(*ast.ExprStmt)
				if !ok {
					break
				}
				text := simpleCall(call.X)
				if text == "t.Helper()" {
					continue
				}
				gated[d.Name.Name] = text == want[d.Name.Name]
				break
			}
		}
	}
	for _, name := range append(append([]string{}, fixtureConstructors...), engineEntries...) {
		if done, found := gated[name]; !found {
			t.Errorf("%s not found", name)
		} else if !done {
			t.Errorf("%s does not start with %s: its tests would run in the other layer too", name, want[name])
		}
	}
}

// simpleCall is a call expression's text: its function's name and its identifier arguments ("" for any other).
func simpleCall(expr ast.Expr) string {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return ""
	}
	var name string
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		if receiver, ok := fun.X.(*ast.Ident); ok {
			name = receiver.Name + "." + fun.Sel.Name
		}
	}
	var args []string
	for _, arg := range call.Args {
		id, ok := arg.(*ast.Ident)
		if !ok {
			return ""
		}
		args = append(args, id.Name)
	}
	return name + "(" + strings.Join(args, ", ") + ")"
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestTheLayerScanFollowsHelpersAndStopsAtABubble checks the scan on a package of its own: a wait reached through a
// helper is found, one in an eachBackendVirtual body is not, and a marker excuses one.
func TestTheLayerScanFollowsHelpersAndStopsAtABubble(t *testing.T) {
	dir := t.TempDir()
	writeText(t, filepath.Join(dir, "a_test.go"), `package lane
import ("os"; "os/exec"; "testing"; "time"; "example.com/pty")
type ran struct{}
func (r *ran) stillRunning(d time.Duration) bool { return true }
func waitUntil(d time.Duration, f func() bool) bool { time.Sleep(d); return f() }
func newEngine(t *testing.T, name string) *engine { return nil }
type engine struct{}
func (e *engine) background() *ran { return &ran{} }
func eachBackend(t *testing.T, body func(*testing.T, *engine)) { body(t, newEngine(t, "rex")) }
func eachBackendVirtual(t *testing.T, body func(*testing.T, *engine)) { body(t, newEngine(t, "rex")) }
func realTime(t *testing.T, why string) {}
func held(t *testing.T, e *engine) { e.background().stillRunning(time.Second) }
func TestThroughAHelper(t *testing.T) { eachBackend(t, func(t *testing.T, e *engine) { held(t, e) }) }
func TestSleeping(t *testing.T) { eachBackend(t, func(t *testing.T, e *engine) { time.Sleep(time.Second) }) }
func TestInABubble(t *testing.T) { eachBackendVirtual(t, func(t *testing.T, e *engine) { held(t, e) }) }
func TestMarked(t *testing.T) { realTime(t, "native"); eachBackend(t, func(t *testing.T, e *engine) { held(t, e) }) }
func TestNoEngine(t *testing.T) { waitUntil(time.Second, func() bool { return true }) }
func TestNoWait(t *testing.T) { eachBackend(t, func(t *testing.T, e *engine) {}) }
func writeScript(t *testing.T, path, body string) {}
func osTest(t *testing.T, why string) {}
func (e *engine) fakeTool() { writeScript(nil, "tool", "exit 0") }
func TestAScriptInABubble(t *testing.T) { eachBackendVirtual(t, func(t *testing.T, e *engine) { e.fakeTool() }) }
func TestAScriptMarked(t *testing.T) { osTest(t, "a script"); eachBackend(t, func(t *testing.T, e *engine) { e.fakeTool() }) }
func started() { writeScript(nil, "x", "") }
func TestALocalNamedAsAHelper(t *testing.T) { eachBackendVirtual(t, func(t *testing.T, e *engine) { started := 1; _ = started }) }
func TestMarkedInABubble(t *testing.T) { osTest(t, "a script"); eachBackendVirtual(t, func(t *testing.T, e *engine) {}) }
func (e *engine) run(argv ...string) (int, string, string) { return 0, "", "" }
func TestAnEngineWait(t *testing.T) { eachBackend(t, func(t *testing.T, e *engine) { e.run("wait", "lane-a", "--timeout-min", "0.1") }) }
func TestANoWaitSend(t *testing.T) { eachBackend(t, func(t *testing.T, e *engine) { e.run("send", "lane-a", "x", "--no-wait") }) }
func TestATimer(t *testing.T) { eachBackend(t, func(t *testing.T, e *engine) { <-time.After(time.Second) }) }
type lifecycle struct{}
func newLifecycle(t *testing.T) *lifecycle { writeScript(nil, "herdr", ""); return &lifecycle{} }
func (l *lifecycle) lane() { exec.Command("lane").Run() }
func TestAFixturesScript(t *testing.T) { l := newLifecycle(t); l.lane() }
func TestABareScript(t *testing.T) { writeScript(nil, "tool", "exit 0") }
func TestAMarkedBareScript(t *testing.T) { osTest(t, "a script"); writeScript(nil, "tool", "exit 0") }
func TestAnEngineBesideAFixture(t *testing.T) { newLifecycle(t); eachBackend(t, func(t *testing.T, e *engine) {}) }
func TestAMarkerAfterTheEngine(t *testing.T) { e := newEngine(t, "rex"); _ = e; osTest(t, "a script") }
func TestAMarkerInASubtest(t *testing.T) { t.Run("x", func(t *testing.T) { osTest(t, "the marker's own test") }) }
func TestALateOSTest(t *testing.T) { writeScript(nil, "x", ""); osTest(t, "late") }
func TestOSTestOnlyInASubtest(t *testing.T) { exec.Command("x").Run(); t.Run("x", func(t *testing.T) { osTest(t, "x") }) }
func TestOSBeforeAFixture(t *testing.T) { exec.Command("x").Run(); newLifecycle(t) }
func TestAFixtureOnlyInASubtest(t *testing.T) { t.Run("x", func(t *testing.T) { newLifecycle(t).lane() }) }
func lifecycleOf(t *testing.T) *lifecycle { t.Helper(); return newLifecycle(t) }
func TestAFixtureThroughAHelperFirst(t *testing.T) { l := lifecycleOf(t); l.lane() }
func TestAPseudoTerminal(t *testing.T) { pty.Open() }
func TestAnExecutableWritten(t *testing.T) { os.WriteFile("x", nil, 0o755) }
func TestAPlainFileWritten(t *testing.T) { os.WriteFile("x", nil, 0o644) }
func TestADirectoryChmodded(t *testing.T) { os.Chmod("d", 0o755) }
type spy struct{ *quiet; run func() } // a field beside an embedded type: the field, not the fallback
type hook struct{}
type quiet struct{}
func (q *quiet) look() {}
func (h *hook) run() { writeScript(nil, "hook", "") }
type outer struct{ *hook }
func newSpy(t *testing.T) *spy { return &spy{run: func() {}} }
func TestAFieldCall(t *testing.T) { s := newSpy(t); s.run() }
func TestAPromotedMethod(t *testing.T) { o := &outer{}; o.run() }
func TestAShadowedName(t *testing.T) { s := newSpy(t); for _, s := range []*hook{{}} { s.run() } }
type loud struct{}
func (l *loud) look() { writeScript(nil, "loud", "") }
type calm struct{ *quiet }
func TestAPromotedQuietMethod(t *testing.T) { c := &calm{}; c.look() }
`)
	g := readTestCallGraph(t, dir)
	found := g.realTimeEngineTests()
	if len(found) != 4 || found["TestThroughAHelper"] == nil || found["TestSleeping"] == nil ||
		found["TestAnEngineWait"] == nil || found["TestATimer"] == nil {
		t.Errorf("found %v", found)
	}
	if marked := g.markedInABubble(); len(marked) != 1 || marked[0] != "TestMarkedInABubble" {
		t.Errorf("marked in a bubble %v", marked)
	}
	if scripts := g.unmarkedOSTests(); !slices.Equal(scripts, []string{"TestABareScript", "TestAFixtureOnlyInASubtest",
		"TestALateOSTest", "TestAPromotedMethod", "TestAPseudoTerminal", "TestAScriptInABubble", "TestAShadowedName",
		"TestAnEngineBesideAFixture", "TestAnExecutableWritten", "TestOSBeforeAFixture", "TestOSTestOnlyInASubtest"}) {
		t.Errorf("scripts %v", scripts)
	}
	if beside := g.engineBesideAFixture(); !slices.Equal(beside, []string{"TestAnEngineBesideAFixture"}) {
		t.Errorf("an engine beside a fixture %v", beside)
	}
	if late := g.markerNotFirst(); !slices.Equal(late, []string{"TestAMarkerAfterTheEngine"}) {
		t.Errorf("a marker after the engine %v", late)
	}
	for test, want := range map[string]string{"TestAScriptMarked": osLayer, "TestAFixturesScript": osLayer,
		"TestAMarkedBareScript": osLayer, "TestNoWait": logicLayer, "TestInABubble": logicLayer,
		"TestNoEngine": "", "TestAMarkerInASubtest": ""} {
		if got := g.layerOf(test); got != want {
			t.Errorf("%s in layer %q, want %q", test, got, want)
		}
	}
}
