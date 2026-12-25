package lane

// The in-process fake's one lock (#519, after #517): a background wait or watch reads and writes the fake's panes and
// calls while the test's goroutine closes, moves or changes a pane beside it, so every member of fakeLane that touches
// that state holds fakeLane.mu, none calls another member that takes it (a sync.Mutex does not re-enter), and the
// tests reach the fake's pane table, calls, notices and sidebar only through those members. Checked on the package's
// own source, type-checked (go/types), and under -race by a wait beside which the test closes, moves and adds panes.

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// statelessProviderMembers are the members of fakes.Provider and LaneBackend that touch none of the fake's state
// (their answer is a constant or a field set before any run), so fakeLane needs no locked member for them.
var statelessProviderMembers = map[string]string{
	"Name": "a constant", "Label": "a constant", "Place": "a constant", "WorkspaceMetavar": "a constant",
	"PaneEnv": "a constant", "PaneNoun": "a constant", "IDKeys": "a constant",
	"Capabilities":     "the capability flags, set by New",
	"Where":            "its arguments only",
	"ReadHint":         "its arguments only",
	"AgentReadHint":    "its arguments only",
	"ChildEnv":         "a constant",
	"Unresponsive":     "a constant",
	"RestoresIdentity": "a constant",
	"RestoreIdentity":  "a constant",
}

// rawFakeFields are the fields of the fake a test may not reach past its lock: the pane table and its order, the
// workspaces, the calls, the notices and sidebar reports a run adds, the embedded Provider and State (whose members
// take no lock) and the lock itself.
var rawFakeFields = map[string]bool{"Panes": true, "Order": true, "WorkspaceList": true, "Calls": true,
	"Notices": true, "Sidebar": true, "Provider": true, "State": true, "mu": true}

// fakesPath is the import path of the fakes package.
const fakesPath = "github.com/whirmill/loomatic/tools/loomux/internal/fakes"

// fakeScan is a package type-checked from its source: its own files (test files included), the module's packages
// it imports from theirs, every other import (the standard library, other modules) an empty package. The fake's types
// (fakeLane, engine, fakes.Provider and State) are the module's own, so their fields and methods resolve; what the
// empty packages leave undefined is an error the scan ignores. Offline and with no go command: the test's environment
// is scrubbed (gokit).
type fakeScan struct {
	fset  *token.FileSet
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

// moduleRoot is the directory of the module's go.mod above the test's directory, and the module's path.
func moduleRoot(t *testing.T) (string, string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if module, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
					return dir, strings.TrimSpace(module)
				}
			}
			t.Fatalf("no module line in %s/go.mod", dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

// packageFiles are the Go files of dir this platform builds, parsed: with tests, its _test.go files of the same
// package too (an external _test package's left out).
func packageFiles(t *testing.T, fset *token.FileSet, dir string, tests bool) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || (!tests && strings.HasSuffix(name, "_test.go")) {
			continue
		}
		if match, err := build.Default.MatchFile(dir, name); err != nil || !match {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(file.Name.Name, "_test") {
			out = append(out, file)
		}
	}
	return out
}

// sourceImporter imports the module's packages from their source, and every other one as an empty package.
type sourceImporter struct {
	t            *testing.T
	fset         *token.FileSet
	root, module string
	done         map[string]*types.Package
}

func (s *sourceImporter) Import(path string) (*types.Package, error) {
	if pkg := s.done[path]; pkg != nil {
		return pkg, nil
	}
	rest, ours := strings.CutPrefix(path, s.module+"/")
	if !ours {
		name := filepath.Base(path)
		if len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = filepath.Base(filepath.Dir(path)) // math/rand/v2
		}
		pkg := types.NewPackage(path, name)
		pkg.MarkComplete()
		s.done[path] = pkg
		return pkg, nil
	}
	files := packageFiles(s.t, s.fset, filepath.Join(s.root, filepath.FromSlash(rest)), false)
	config := types.Config{Importer: s, Error: func(error) {}}
	pkg, _ := config.Check(path, s.fset, files, nil)
	s.done[path] = pkg
	return pkg, nil
}

// scanPackage is dir's package (tests included) type-checked.
func scanPackage(t *testing.T, dir string) *fakeScan {
	t.Helper()
	root, module := moduleRoot(t)
	fset := token.NewFileSet()
	files := packageFiles(t, fset, dir, true)
	if len(files) == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
	info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}}
	importer := &sourceImporter{t: t, fset: fset, root: root, module: module, done: map[string]*types.Package{}}
	config := types.Config{Importer: importer, Error: func(error) {}}
	pkg, _ := config.Check(files[0].Name.Name, fset, files, info)
	return &fakeScan{fset: fset, files: files, info: info, pkg: pkg}
}

// named is t's named type, through one pointer and any alias (nil for another type).
func named(t types.Type) *types.Named {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	result, _ := types.Unalias(t).(*types.Named)
	return result
}

// isFakeLane is whether t is fakeLane (or a pointer to it), the scanned package's.
func (s *fakeScan) isFakeLane(t types.Type) bool {
	found := named(t)
	return found != nil && found.Obj().Pkg() == s.pkg && found.Obj().Name() == "fakeLane"
}

// guarded is whether t is the in-process fake or what it embeds: fakeLane, fakes.Provider or fakes.State (or a
// pointer to one).
func (s *fakeScan) guarded(t types.Type) bool {
	if s.isFakeLane(t) {
		return true
	}
	found := named(t)
	return found != nil && found.Obj().Pkg() != nil && found.Obj().Pkg().Path() == fakesPath &&
		(found.Obj().Name() == "Provider" || found.Obj().Name() == "State")
}

// ownMember is whether function is a method of fakeLane or lockedStream (the fake's own: it may reach its fields).
func ownMember(function *ast.FuncDecl) bool {
	name := receiverType(function)
	return name == "fakeLane" || name == "lockedStream"
}

// receiverType is a method's receiver type name ("" for a function).
func receiverType(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return ""
	}
	expr := function.Recv.List[0].Type
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

// muCall is whether stmt is `x.mu.<method>()` (deferred: `defer x.mu.<method>()`), x of type fakeLane: whatever x
// is named, a receiver or an alias of it.
func (s *fakeScan) muCall(stmt ast.Stmt, method string, deferred bool) bool {
	var call *ast.CallExpr
	switch node := stmt.(type) {
	case *ast.ExprStmt:
		if !deferred {
			call, _ = node.X.(*ast.CallExpr)
		}
	case *ast.DeferStmt:
		if deferred {
			call = node.Call
		}
	}
	if call == nil {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != method {
		return false
	}
	field, ok := selector.X.(*ast.SelectorExpr)
	if !ok || field.Sel.Name != "mu" {
		return false
	}
	selection := s.info.Selections[field]
	return selection != nil && selection.Kind() == types.FieldVal && s.isFakeLane(selection.Recv())
}

// lockOf is whether body takes mu as one of its own statements (not in a branch, not in a function literal), and
// what leaves it held: a return before a release, or the end of the body ("" when every path releases it, by a defer
// or an Unlock).
func (s *fakeScan) lockOf(body *ast.BlockStmt) (bool, string) {
	for index, stmt := range body.List {
		if s.muCall(stmt, "Lock", false) {
			held, why := s.release(body.List[index+1:])
			if why == "" && held {
				why = s.line(body.Rbrace) + ": its body ends holding mu"
			}
			return true, why
		}
	}
	return false, ""
}

// release walks stmts with mu held: whether it is still held after them, and the first return reached holding it.
func (s *fakeScan) release(stmts []ast.Stmt) (bool, string) {
	for _, stmt := range stmts {
		switch {
		case s.muCall(stmt, "Unlock", true):
			return false, "" // every later path, returns included
		case s.muCall(stmt, "Unlock", false):
			return false, ""
		}
		if ret, ok := stmt.(*ast.ReturnStmt); ok {
			return true, s.line(ret.Pos()) + ": returns holding mu"
		}
		for _, block := range nestedBlocks(stmt) {
			if _, why := s.release(block); why != "" {
				return true, why
			}
		}
	}
	return true, ""
}

// nestedBlocks are the statement lists stmt runs (its branches, loop bodies and cases; a function literal's are not).
func nestedBlocks(stmt ast.Stmt) [][]ast.Stmt {
	switch node := stmt.(type) {
	case *ast.BlockStmt:
		return [][]ast.Stmt{node.List}
	case *ast.IfStmt:
		out := [][]ast.Stmt{node.Body.List}
		if node.Else != nil {
			out = append(out, []ast.Stmt{node.Else})
		}
		return out
	case *ast.ForStmt:
		return [][]ast.Stmt{node.Body.List}
	case *ast.RangeStmt:
		return [][]ast.Stmt{node.Body.List}
	case *ast.LabeledStmt:
		return [][]ast.Stmt{{node.Stmt}}
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		var out [][]ast.Stmt
		ast.Inspect(node, func(child ast.Node) bool {
			switch clause := child.(type) {
			case *ast.CaseClause:
				out = append(out, clause.Body)
				return false
			case *ast.CommClause:
				out = append(out, clause.Body)
				return false
			case *ast.FuncLit:
				return false
			}
			return true
		})
		return out
	}
	return nil
}

func (s *fakeScan) line(pos token.Pos) string {
	position := s.fset.Position(pos)
	return filepath.Base(position.Filename) + ":" + strconv.Itoa(position.Line)
}

// fakeLaneMethod is the method of fakeLane (its own, not the embedded Provider's) selector names, through any
// expression of type fakeLane (the receiver, an alias, a field) or as a method expression ((*fakeLane).X): "" for any
// other selector.
func (s *fakeScan) fakeLaneMethod(selector *ast.SelectorExpr) string {
	selection := s.info.Selections[selector]
	if selection == nil || (selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr) {
		return ""
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return ""
	}
	if receiver := method.Type().(*types.Signature).Recv(); receiver != nil && s.isFakeLane(receiver.Type()) {
		return method.Name()
	}
	return ""
}

// fakeLaneCallees are the methods of fakeLane body calls or takes as a value anywhere (branches and function literals
// included): what it may run, for re-entry.
func (s *fakeScan) fakeLaneCallees(body *ast.BlockStmt) []string {
	var out []string
	ast.Inspect(body, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if method := s.fakeLaneMethod(selector); method != "" {
				out = append(out, method)
			}
		}
		return true
	})
	return out
}

// surelyCalled are the methods of fakeLane body calls in its own statements, whatever the path to them: not in a
// branch, a loop, a function literal or the right of && or ||, and not a method value it only takes.
func (s *fakeScan) surelyCalled(body *ast.BlockStmt) []string {
	var out []string
	for _, stmt := range body.List {
		switch stmt.(type) {
		case *ast.ExprStmt, *ast.AssignStmt, *ast.ReturnStmt, *ast.DeclStmt:
		default:
			continue
		}
		ast.Inspect(stmt, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.BinaryExpr:
				if node.Op == token.LAND || node.Op == token.LOR {
					ast.Inspect(node.X, func(inner ast.Node) bool { return s.calledHere(inner, &out) })
					return false
				}
			}
			return s.calledHere(node, &out)
		})
	}
	return out
}

// calledHere adds the fakeLane method node calls to out: whether to look inside node.
func (s *fakeScan) calledHere(node ast.Node, out *[]string) bool {
	switch node := node.(type) {
	case *ast.FuncLit:
		return false
	case *ast.CallExpr:
		if selector, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok {
			if method := s.fakeLaneMethod(selector); method != "" {
				*out = append(*out, method)
			}
		}
	}
	return true
}

// rawAccesses are the selectors of a raw field (rawFakeFields) of the fake, typed (an expression of type fakeLane,
// fakes.Provider or fakes.State, through embedding too), outside the fake's own members ("file:line: ...").
func (s *fakeScan) rawAccesses() []string {
	var out []string
	for _, file := range s.files {
		ast.Inspect(file, func(node ast.Node) bool {
			if function, ok := node.(*ast.FuncDecl); ok && ownMember(function) {
				return false
			}
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || !rawFakeFields[selector.Sel.Name] {
				return true
			}
			selection := s.info.Selections[selector]
			if selection != nil && selection.Kind() == types.FieldVal && s.guarded(selection.Recv()) {
				out = append(out, s.line(selector.Pos())+": "+types.ExprString(selector)+" past the fake's lock: use "+
					"its locked members (paneView, setPane, callList, resetCalls, noticeList...)")
			}
			return true
		})
	}
	return out
}

// fakeLockFindings are what breaks the lock's rules in dir's package, sorted:
//   - a member of members (the fake's backend and Provider members, the stateless ones excepted) that fakeLane does
//     not declare, or that is not sure to take mu: neither a <receiver>.mu.Lock() statement of its own body nor a
//     call, in one of its own statements, of a member sure to take it;
//   - a method of lockedStream not sure to take mu the same way;
//   - a method of either that takes mu and leaves it held on a path, or calls, anywhere in its body and through any
//     expression of fakeLane's type, a member that may take it (one that takes it, or calls one that may, anywhere);
//   - a raw field of the fake reached outside fakeLane's and lockedStream's own members.
func fakeLockFindings(t *testing.T, dir string, members []string) []string {
	t.Helper()
	s := scanPackage(t, dir)
	if s.pkg == nil {
		t.Fatalf("%s did not type-check", dir)
	}
	findings := s.rawAccesses()
	bodies := map[string]*ast.BlockStmt{}  // fakeLane's methods
	streams := map[string]*ast.BlockStmt{} // lockedStream's
	for _, file := range s.files {
		for _, decl := range file.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok && function.Body != nil {
				switch receiverType(function) {
				case "fakeLane":
					bodies[function.Name.Name] = function.Body
				case "lockedStream":
					streams[function.Name.Name] = function.Body
				}
			}
		}
	}
	if len(bodies) == 0 {
		t.Fatalf("no fakeLane in %s", dir)
	}
	locks := map[string]bool{}
	calls := map[string][]string{}
	sure := map[string][]string{}
	for name, body := range bodies {
		var why string
		locks[name], why = s.lockOf(body)
		if why != "" {
			findings = append(findings, "fakeLane."+name+": "+why)
		}
		calls[name], sure[name] = s.fakeLaneCallees(body), s.surelyCalled(body)
	}
	mayLock, mustLock := map[string]bool{}, map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name := range bodies {
			if !mayLock[name] && (locks[name] || anyOf(calls[name], mayLock)) {
				mayLock[name], changed = true, true
			}
			if !mustLock[name] && (locks[name] || anyOf(sure[name], mustLock)) {
				mustLock[name], changed = true, true
			}
		}
	}
	reentries := func(owner string, callees []string) {
		for _, callee := range callees {
			if mayLock[callee] {
				findings = append(findings, owner+" takes mu and calls fakeLane."+callee+", which may take it "+
					"again: call the embedded Provider's member or an unlocked helper")
			}
		}
	}
	for name := range bodies {
		if locks[name] {
			reentries("fakeLane."+name, calls[name])
		}
	}
	noLock := " does not take mu (a <receiver>.mu.Lock() statement of its own body, or a call of a member that takes " +
		"it in one of its own statements)"
	for name, body := range streams {
		locked, why := s.lockOf(body)
		switch {
		case why != "":
			findings = append(findings, "lockedStream."+name+": "+why)
		case !locked && !anyOf(s.surelyCalled(body), mustLock):
			findings = append(findings, "lockedStream."+name+noLock)
		}
		if locked {
			reentries("lockedStream."+name, s.fakeLaneCallees(body))
		}
	}
	for _, member := range members {
		switch {
		case statelessProviderMembers[member] != "":
		case bodies[member] == nil:
			findings = append(findings, "fakeLane does not declare "+member+": the embedded Provider's runs without mu")
		case !mustLock[member]:
			findings = append(findings, "fakeLane."+member+noLock)
		}
	}
	sort.Strings(findings)
	return findings
}

func anyOf(names []string, set map[string]bool) bool {
	for _, name := range names {
		if set[name] {
			return true
		}
	}
	return false
}

// fakeMembers are the members fakeLane must lock: LaneBackend's and the embedded fakes.Provider's exported ones.
func fakeMembers() []string {
	seen := map[string]bool{}
	for _, kind := range []reflect.Type{reflect.TypeFor[LaneBackend](), reflect.TypeFor[*fakes.Provider]()} {
		for index := range kind.NumMethod() {
			seen[kind.Method(index).Name] = true
		}
	}
	var out []string
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// TestTheLaneFakeHoldsOneLock keeps the in-process fake safe beside a background run (#519): every member of
// LaneBackend and of the embedded fakes.Provider that touches state is a member of fakeLane that takes mu and
// releases it on every path, none that takes it calls another that may, and no test reaches the fake's pane table,
// calls, notices or sidebar past it, whatever its variable is named.
func TestTheLaneFakeHoldsOneLock(t *testing.T) {
	for _, finding := range fakeLockFindings(t, ".", fakeMembers()) {
		t.Error(finding)
	}
}

// TestTheFakeLockScanFindsEachBreak checks the scan on a package of its own, which embeds the real fakes.Provider.
// Members: one left to the embedded Provider, one with no lock, one locking (or calling a locked member) only in a
// function literal or in a branch, one only taking a locked member as a value, one returning or ending its body
// holding the lock, and re-entry through a helper of another receiver name, an alias of the receiver or a method
// expression are found; a locked member calling the Provider's, one releasing before a stand-in, and an unlocked one
// delegating to a locked one (by a call or a method expression) pass. lockedStream's methods: one with no lock and
// one re-entering are found, a locked one passes. Raw fields: reached through e.fake, an engine of another name, a var
// alias, a chained alias, a *fakeLane parameter, a type alias, a fresh fake, the embedded State, or a bare
// fakes.Provider are found; a method named like a field, another type's field of that name and the fake's own
// members pass.
func TestTheFakeLockScanFindsEachBreak(t *testing.T) {
	dir := t.TempDir()
	writeText(t, filepath.Join(dir, "a_test.go"), "package lane\n"+
		"import (\"sync\"; \"github.com/whirmill/loomatic/tools/loomux/internal/fakes\")\n"+
		"type fakeLane struct{ *fakes.Provider; mu sync.Mutex; onX func() }\n"+
		"func newFakeProvider() *fakeLane { return &fakeLane{Provider: fakes.New()} }\n"+
		"func (f *fakeLane) Locked() { f.mu.Lock(); defer f.mu.Unlock(); f.Provider.Move(\"p\"); _ = f.Order }\n"+ // ok
		"func (f *fakeLane) Delegating() { f.Locked() }\n"+ // ok: it takes no lock itself
		"func (fl *fakeLane) helper() { fl.Locked() }\n"+
		"func (f *fakeLane) Reentering() { f.mu.Lock(); defer f.mu.Unlock(); f.helper() }\n"+ // through a helper
		"func (g *fakeLane) Aliased() { g.mu.Lock(); defer g.mu.Unlock(); h := g; h.Locked() }\n"+ // through an alias
		"func (f *fakeLane) Unlocked() { _ = f.Order }\n"+
		"func (f *fakeLane) Nested() { func() { f.mu.Lock(); defer f.mu.Unlock() }(); _ = f.Order }\n"+
		"func (f *fakeLane) Branch(x bool) { if x { f.mu.Lock(); defer f.mu.Unlock() }; _ = f.Order }\n"+
		"func (f *fakeLane) EarlyReturn() {\n"+
		"\tf.mu.Lock()\n"+
		"\tif f.Streams {\n"+
		"\t\treturn\n"+ // 16: returns holding it
		"\t}\n"+
		"\tdefer f.mu.Unlock()\n"+
		"}\n"+
		"func (f *fakeLane) Released() {\n"+
		"\tf.mu.Lock()\n"+
		"\tif onX := f.onX; onX != nil { f.mu.Unlock(); onX(); return }\n"+ // ok: released first
		"\tdefer f.mu.Unlock()\n"+
		"}\n"+
		"func (f *fakeLane) Panes(*float64) { f.mu.Lock(); defer f.mu.Unlock() }\n"+
		"type lockedStream struct{ fake *fakeLane }\n"+
		"func (s *lockedStream) Next() { _ = s.fake.Calls }\n"+ // 28: the stream takes no lock
		"func (s *lockedStream) Follow() { s.fake.mu.Lock(); defer s.fake.mu.Unlock(); s.fake.Locked() }\n"+ // re-entry
		"func (s *lockedStream) Close() { s.fake.mu.Lock(); defer s.fake.mu.Unlock(); _ = s.fake.Calls }\n"+ // ok
		"func (f *fakeLane) CallInBranch(x bool) { if x { f.Locked() }; _ = f.Order }\n"+
		"func (f *fakeLane) CallInFuncLit() { func() { f.Locked() }(); _ = f.Order }\n"+
		"func (f *fakeLane) MethodValue() { _ = f.Locked; _ = f.Order }\n"+ // a value it never calls
		"func (f *fakeLane) EndHolding() {\n"+
		"\tf.mu.Lock()\n"+
		"\t_ = f.Order\n"+
		"}\n"+ // 36: ends holding it
		"func (f *fakeLane) ByExpr() { f.mu.Lock(); defer f.mu.Unlock(); (*fakeLane).Locked(f) }\n"+ // re-entry
		"func (f *fakeLane) DelegatingByExpr() { (*fakeLane).Locked(f) }\n") // ok: a method expression
	writeText(t, filepath.Join(dir, "b_test.go"), "package lane\n"+
		"import \"github.com/whirmill/loomatic/tools/loomux/internal/fakes\"\n"+
		"type engine struct{ fake *fakeLane }\n"+
		"type other struct{ Calls []int }\n"+
		"func (e *engine) helper() {\n"+
		"\t_ = e.fake.Calls\n"+ // 6
		"\tvar g = e.fake\n"+
		"\t_ = g.Notices\n"+ // 8: a var alias
		"\ta := e.fake\n"+
		"\tb := a\n"+
		"\t_ = b.WorkspaceList\n"+ // 11: a chained alias
		"\t_ = e.fake.State.Sidebar\n"+ // 12: through State (State and Sidebar)
		"\te.fake.Panes(nil)\n"+ // a member
		"\t_ = other{}.Calls\n"+ // not the fake
		"}\n"+
		"func run(eng *engine) { _ = eng.fake.Calls }\n"+ // 16: another name
		"func reach(f *fakeLane) { _ = f.Provider.Order }\n"+ // 17: a parameter (Provider and Order)
		"func fresh() { _ = newFakeProvider().Calls }\n"+ // 18: a fresh fake
		"func bare() { raw := fakes.New(); _ = raw.Calls }\n"+ // 19: the Provider alone
		"type laneAlias = fakeLane\n"+
		"func aliased(a *laneAlias) { _ = a.Calls }\n") // 21: through a type alias
	got := fakeLockFindings(t, dir, []string{"Aliased", "Branch", "ByExpr", "CallInBranch", "CallInFuncLit",
		"Delegating", "DelegatingByExpr", "EarlyReturn", "EndHolding", "Locked", "MethodValue", "Missing", "Name",
		"Nested", "Panes", "Reentering", "Released", "Unlocked"})
	past := " past the fake's lock: use its locked members (paneView, setPane, callList, resetCalls, noticeList...)"
	noLock := " does not take mu (a <receiver>.mu.Lock() statement of its own body, or a call of a member that " +
		"takes it in one of its own statements)"
	reentry := ", which may take it again: call the embedded Provider's member or an unlocked helper"
	want := []string{
		"b_test.go:11: b.WorkspaceList" + past,
		"b_test.go:12: e.fake.State" + past,
		"b_test.go:12: e.fake.State.Sidebar" + past,
		"b_test.go:16: eng.fake.Calls" + past,
		"b_test.go:17: f.Provider" + past,
		"b_test.go:17: f.Provider.Order" + past,
		"b_test.go:18: newFakeProvider().Calls" + past,
		"b_test.go:19: raw.Calls" + past,
		"b_test.go:21: a.Calls" + past,
		"b_test.go:6: e.fake.Calls" + past,
		"b_test.go:8: g.Notices" + past,
		"fakeLane does not declare Missing: the embedded Provider's runs without mu",
		"fakeLane.Aliased takes mu and calls fakeLane.Locked" + reentry,
		"fakeLane.Branch" + noLock,
		"fakeLane.ByExpr takes mu and calls fakeLane.Locked" + reentry,
		"fakeLane.CallInBranch" + noLock,
		"fakeLane.CallInFuncLit" + noLock,
		"fakeLane.EarlyReturn: a_test.go:16: returns holding mu",
		"fakeLane.EndHolding: a_test.go:36: its body ends holding mu",
		"fakeLane.MethodValue" + noLock,
		"fakeLane.Nested" + noLock,
		"fakeLane.Reentering takes mu and calls fakeLane.helper" + reentry,
		"fakeLane.Unlocked" + noLock,
		"lockedStream.Follow takes mu and calls fakeLane.Locked" + reentry,
		"lockedStream.Next" + noLock,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestAPaneClosedMovedOrAddedBesideABackgroundWaitIsUnderTheFakesLock is #519's race: a background wait follows a
// lane (by its events or by polling) while the test closes another lane's pane behind the provider's back, moves a
// third to a new ID and adds one, then lets the wait end on its result. Under -race it is clean only when the test's
// pane changes take the lock the wait's reads hold; the wait sees none of them as its lane's.
func TestAPaneClosedMovedOrAddedBesideABackgroundWaitIsUnderTheFakesLock(t *testing.T) {
	for _, streams := range []bool{true, false} {
		name := "poll"
		if streams {
			name = "events"
		}
		t.Run(name, func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				e.fake.Streams = streams
				if !streams { // the poll's bounded wait for a state, on the bubble's clock (the fake's returns at once)
					e.fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
						state, failure := e.fake.waitState(target, until, 0)
						if failure == "timeout" {
							// sleep virtual: the multiplexer's bounded wait for a state, on the bubble's clock
							time.Sleep(time.Duration(timeoutMS) * time.Millisecond)
						}
						return state, failure
					}
				}
				pane, result := sentWorking(t, e, "lane-a")
				closing, moving := e.lane("lane-c", "idle"), e.lane("lane-m", "idle")
				r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "30")
				if !r.stillRunning(5 * time.Second) {
					t.Fatalf("it ended with its lane working: %d %s %s", r.code, r.out, r.errs)
				}
				e.fake.Vanish(closing)
				moved := e.fake.Move(moving)
				added := e.fake.AddPane("editor", "")
				if !r.stillRunning(5 * time.Second) {
					t.Fatalf("it ended on other panes' changes: %d %s %s", r.code, r.out, r.errs)
				}
				os.WriteFile(result, []byte("the task\nRESULT: done\n"), 0o644)
				e.setAgent(pane, "idle")
				r.wait(t, time.Minute)
				if r.code != 0 || !strings.Contains(r.out, "ends with 'RESULT: done'") {
					t.Errorf("its result: %d %s %s", r.code, r.out, r.errs)
				}
				if e.paneView(closing) != nil || e.paneView(moving) != nil || e.paneView(moved) == nil ||
					e.paneView(added) == nil {
					t.Errorf("the fake's panes: closed %v, moved %v -> %v, added %v", e.paneView(closing),
						e.paneView(moving), e.paneView(moved), e.paneView(added))
				}
			})
		})
	}
}

// TestTheFakesStreamRunsADropsHookOutsideItsLock: a dropped connection's OnDrop (a test's, which may close the pane)
// runs once the stream let the fake's lock go, so a hook that calls the fake does not deadlock it.
func TestTheFakesStreamRunsADropsHookOutsideItsLock(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "working")
		e.fake.Drops, e.fake.OnDrop = 1, func() { e.fake.Vanish(pane) }
		stream, err := e.fake.Events([]string{pane})
		if err != nil {
			t.Fatal(err)
		}
		if event, err := stream.Next(0); event != nil || !droppedWith(err, provider.EventsUnavailable) ||
			e.paneView(pane) != nil {
			t.Errorf("the drop: %v %v, pane %v", event, err, e.paneView(pane))
		}
	})
}

// droppedWith is whether err is a provider failure coded code.
func droppedWith(err error, code string) bool {
	got, ok := provider.CodeOf(err)
	return ok && got == code
}
