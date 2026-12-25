package lane

// The in-process fake's one lock (#519, after #517): a background wait or watch reads and writes the fake's panes and
// calls while the test's goroutine closes, moves or changes a pane beside it, so every member of fakeLane that touches
// that state holds fakeLane.mu, none calls another member that takes it (a sync.Mutex does not re-enter), and the
// tests reach the fake's pane table and calls only through those members. Checked from the package's own source, and
// under -race by a wait beside which the test closes, moves and adds panes.

import (
	"go/ast"
	"go/parser"
	"go/token"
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
// workspaces, the calls, the embedded Provider (whose members take no lock) and the lock itself.
var rawFakeFields = map[string]bool{"Panes": true, "Order": true, "WorkspaceList": true, "Calls": true,
	"Provider": true, "mu": true}

// fakeLockFindings are what breaks the lock's rules in dir's test files, sorted: a member of members (the fake's
// backend and Provider members, the stateless ones excepted) that fakeLane does not declare or whose body does not
// take mu; a member of fakeLane that takes mu and calls one that may take it (directly or through its helpers); a
// test reaching a raw field of the fake (rawFakeFields) through e.fake, or a variable set from it, outside
// fakeLane's and lockedStream's own members.
func fakeLockFindings(t *testing.T, dir string, members []string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no test files in %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	bodies := map[string]*ast.BlockStmt{} // fakeLane's members
	var findings []string
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			receiver := receiverType(function)
			if receiver == "fakeLane" {
				bodies[function.Name.Name] = function.Body
			}
			if receiver != "fakeLane" && receiver != "lockedStream" {
				findings = append(findings, rawAccesses(fset, function)...)
			}
		}
	}
	locks := map[string]bool{}
	calls := map[string][]string{}
	for name, body := range bodies {
		ast.Inspect(body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if chain := selectorChain(call.Fun); chain == "f.mu.Lock" {
				locks[name] = true
			} else if member, ok := strings.CutPrefix(chain, "f."); ok && bodies[member] != nil {
				calls[name] = append(calls[name], member)
			}
			return true
		})
	}
	mayLock := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name := range bodies {
			if mayLock[name] {
				continue
			}
			if locks[name] || anyOf(calls[name], mayLock) {
				mayLock[name], changed = true, true
			}
		}
	}
	for name := range bodies {
		if !locks[name] {
			continue
		}
		for _, callee := range calls[name] {
			if mayLock[callee] {
				findings = append(findings, "fakeLane."+name+" takes mu and calls fakeLane."+callee+", which may take it "+
					"again: call the embedded Provider's member or an unlocked helper")
			}
		}
	}
	for _, member := range members {
		switch {
		case statelessProviderMembers[member] != "":
		case bodies[member] == nil:
			findings = append(findings, "fakeLane does not declare "+member+": the embedded Provider's runs without mu")
		case !mayLock[member]:
			findings = append(findings, "fakeLane."+member+" does not take mu")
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

// selectorChain is a selector expression as dotted names ("f.mu.Lock"), "" when it is not one.
func selectorChain(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		if base := selectorChain(node.X); base != "" {
			return base + "." + node.Sel.Name
		}
	}
	return ""
}

// rawAccesses are function's reaches of a raw field of the fake ("file:line: ..."): through e.fake, or a variable it
// sets from e.fake. A method call is a member, not a field (e.fake.Panes(nil) is the locked listing).
func rawAccesses(fset *token.FileSet, function *ast.FuncDecl) []string {
	aliases := map[string]bool{}
	ast.Inspect(function.Body, func(node ast.Node) bool {
		if assign, ok := node.(*ast.AssignStmt); ok && len(assign.Lhs) == len(assign.Rhs) {
			for index, value := range assign.Rhs {
				if ident, ok := assign.Lhs[index].(*ast.Ident); ok && selectorChain(value) == "e.fake" {
					aliases[ident.Name] = true
				}
			}
		}
		return true
	})
	called := map[ast.Expr]bool{}
	var out []string
	ast.Inspect(function.Body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			called[call.Fun] = true
		}
		selector, ok := node.(*ast.SelectorExpr)
		if !ok || !rawFakeFields[selector.Sel.Name] || called[selector] {
			return true
		}
		base := selectorChain(selector.X)
		if base == "e.fake" || aliases[base] {
			position := fset.Position(selector.Pos())
			out = append(out, filepath.Base(position.Filename)+":"+strconv.Itoa(position.Line)+": "+base+"."+selector.Sel.Name+
				" past the fake's lock: use its locked members (paneView, setPane, callList, resetCalls...)")
		}
		return true
	})
	return out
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
// LaneBackend and of the embedded fakes.Provider that touches state is a member of fakeLane that takes mu, none that
// takes it calls another that may, and no test reaches the fake's pane table or calls past it.
func TestTheLaneFakeHoldsOneLock(t *testing.T) {
	for _, finding := range fakeLockFindings(t, ".", fakeMembers()) {
		t.Error(finding)
	}
}

// TestTheFakeLockScanFindsEachBreak checks the scan on a package of its own: a member left to the embedded Provider,
// one declared without the lock, a locked member calling another through a helper that locks, and a test reaching
// the pane table, the calls or the Provider through e.fake or a variable set from it; a locked member calling the
// Provider's, an unlocked one delegating to a locked one, a method call named like a field and the fake's own
// members reaching its fields pass.
func TestTheFakeLockScanFindsEachBreak(t *testing.T) {
	dir := t.TempDir()
	writeText(t, filepath.Join(dir, "a_test.go"), "package lane\n"+
		"import \"sync\"\n"+
		"type fakeLane struct{ mu sync.Mutex }\n"+
		"func (f *fakeLane) Locked() { f.mu.Lock(); defer f.mu.Unlock(); f.Provider.Move(\"p\"); _ = f.Panes }\n"+ // ok
		"func (f *fakeLane) Delegating() { f.Locked() }\n"+ // ok: it takes no lock itself
		"func (f *fakeLane) helper() { f.Locked() }\n"+
		"func (f *fakeLane) Reentering() { f.mu.Lock(); defer f.mu.Unlock(); f.helper() }\n"+ // 7: through a helper
		"func (f *fakeLane) Unlocked() { _ = f.Panes }\n"+ // 8: no lock
		"type lockedStream struct{ fake *fakeLane }\n"+
		"func (s *lockedStream) Next() { _ = s.fake.Calls }\n") // ok: the stream's own member
	writeText(t, filepath.Join(dir, "b_test.go"), "package lane\n"+
		"type engine struct{ fake *fakeLane }\n"+
		"func (e *engine) helper() {\n"+
		"\t_ = e.fake.Calls\n"+ // 4
		"\tfake := e.fake\n"+
		"\t_ = fake.Provider.Panes\n"+ // 6: through an alias
		"\t_ = len(e.fake.Panes)\n"+ // 7
		"\te.fake.Panes(nil)\n"+ // a member
		"\tother := e.other\n"+
		"\t_ = other.Panes\n"+ // not the fake
		"}\n")
	got := fakeLockFindings(t, dir, []string{"Delegating", "Locked", "Missing", "Name", "Reentering", "Unlocked"})
	want := []string{
		"b_test.go:4: e.fake.Calls past the fake's lock: use its locked members (paneView, setPane, callList, resetCalls...)",
		"b_test.go:6: fake.Provider past the fake's lock: use its locked members (paneView, setPane, callList, resetCalls...)",
		"b_test.go:7: e.fake.Panes past the fake's lock: use its locked members (paneView, setPane, callList, resetCalls...)",
		"fakeLane does not declare Missing: the embedded Provider's runs without mu",
		"fakeLane.Reentering takes mu and calls fakeLane.helper, which may take it again: call the embedded Provider's " +
			"member or an unlocked helper",
		"fakeLane.Unlocked does not take mu",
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
