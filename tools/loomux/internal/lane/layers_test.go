package lane

// The lane tests' layers (#458): an engine test that waits (stillRunning, time.Sleep, waitUntil, a timer, a ran's wait,
// or a wait, watch or send --foreground it runs) runs on virtual time (eachBackendVirtual) or says why it waits in real
// time (realTime, osTest), never both. Read from the package's own test files: each Test's calls are followed through
// the package's test helpers (a method call through a variable of a known type to that type's method, else to every
// test method of that name); an eachBackendVirtual body is on virtual time and not followed further. Limits: names
// are scoped per function, not per block (a local declared anywhere in a function hides a helper of that name in all
// of it), and an engine command counts as a wait only with literal words (a command line built at run time is not
// seen).

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// testCallGraph is the package's test functions: each one's calls, and the package calls it makes.
type testCallGraph struct {
	funcs   map[string]*testFunc
	methods map[string][]string // a method name -> the keys of the test methods so named
	tests   []string
}

type testFunc struct {
	calls   map[string]bool // keys: a function's name, (Type).method, or .method when the receiver is unknown
	bubbled map[string]bool // the calls in its eachBackendVirtual bodies
	virtual bool            // it calls eachBackendVirtual
}

// waitKeys are the real-time waits: a ran's stillRunning and wait, waitUntil, the time package's sleeps and timers,
// and engineWait (a wait, a watch or a foreground send run by the engine: its --timeout-min is lane's own wait).
var waitKeys = []string{"(ran).stillRunning", "(ran).wait", "waitUntil", "time.Sleep", "time.After", "time.NewTimer",
	"time.NewTicker", "time.Tick", engineWait}

// engineWait stands for a wait, watch or send --foreground the engine runs (e.run or e.background).
const engineWait = "lane wait, watch or send --foreground"

// engineWaits is whether call, an engine's run or background, runs lane's own wait: a wait, a watch or a foreground
// send (its first argument a literal, --foreground among the literal others).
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
	case "wait", "watch":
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
	g := &testCallGraph{funcs: map[string]*testFunc{}, methods: map[string][]string{}}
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
				// a promoted method: every test method of that name
				stack = append(stack, g.methods[call[strings.Index(call, ").")+2:]]...)
			case strings.HasPrefix(call, "."):
				stack = append(stack, g.methods[call[1:]]...)
			default:
				reached[call] = true
			}
		}
	}
	return reached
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

// osCalls start, signal or lock real processes, or write a script for lane to run.
var osCalls = []string{"writeScript", "exec.Command", "exec.CommandContext", "os.StartProcess", "syscall.ForkExec",
	"syscall.Kill", "syscall.Flock", "unix.Kill"}

// osEngineTests are the engine tests that reach osCalls (newEngine's own claude stub apart), on virtual time or not,
// without osTest: an OS contract, on the real clock (a child's wait is a system call: the bubble's clock would stop).
func (g *testCallGraph) osEngineTests() []string {
	var found []string
	for _, test := range g.tests {
		everything := g.reachFrom(test, true, nil)
		if !(everything["newEngine"] || everything["eachBackendVirtual"]) || everything["osTest"] {
			continue
		}
		if reachesAny(g.reachFrom(test, true, map[string]bool{"newEngine": true}), osCalls) {
			found = append(found, test)
		}
	}
	sort.Strings(found)
	return found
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
	for _, name := range g.osEngineTests() {
		t.Errorf("%s runs the engine beside real processes (a child, a signal, a lock or a script it wrote): mark it "+
			"osTest(t, why), on the real clock", name)
	}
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
import ("testing"; "time")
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
	if scripts := g.osEngineTests(); len(scripts) != 1 || scripts[0] != "TestAScriptInABubble" {
		t.Errorf("scripts %v", scripts)
	}
}
