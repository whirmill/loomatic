package lane

// The background runs of a forwarded wait or watch (#531): box2's `lane forwarded` child of a held wait or watch ends
// on its own once its caller here is gone, still writing into peer-state as it goes (its .remote-pid markers, its
// scratch), so a test that ended its caller and not that child raced TempDir's removal ("directory not empty"). A test
// starts such a run only through startHeld, whose cleanup (registered after newForward's temporary directory, so run
// before its removal) and every end of whose heldRun wait for the forwarded children (awaitForwardedChildren). Checked
// on the package's own source, type-checked (scanPackage): a run spawned through spawnProgram is not one of these (its
// stop waits for its whole session).
//
// A held command is `exec.Command` (or `exec.CommandContext`) of the forward fixture's laneBin (or a local alias of
// it) running `wait`, `watch` or `send ... --foreground` (a send that waits, held there too), or a call of one of the
// package's functions that return one; the guard follows it within a function through `:=`, `=`, `var`, a local alias
// and a struct field (an assignment or a keyed literal), and flags its Start. Out of its reach: a command passed to
// another function that starts it, an argv the scan cannot read (`args...`), and the control flow of a path reaching
// awaitForwardedChildren (any call on it counts).

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// forwardObjects are the forward fixture's laneBin field and its startHeld and awaitForwardedChildren methods, as
// the scanned package declares them (nil when it has none).
func (s *fakeScan) forwardObjects() (laneBin, startHeld, await types.Object) {
	found, _ := s.pkg.Scope().Lookup("forward").(*types.TypeName)
	if found == nil {
		return nil, nil, nil
	}
	pointer := types.NewPointer(found.Type())
	laneBin, _, _ = types.LookupFieldOrMethod(pointer, true, s.pkg, "laneBin")
	startHeld, _, _ = types.LookupFieldOrMethod(pointer, true, s.pkg, "startHeld")
	await, _, _ = types.LookupFieldOrMethod(pointer, true, s.pkg, "awaitForwardedChildren")
	return laneBin, startHeld, await
}

// callee is the function or method call calls, when the scan resolves it.
func (s *fakeScan) callee(call *ast.CallExpr) types.Object {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return s.info.Uses[fun]
	case *ast.SelectorExpr:
		if selection := s.info.Selections[fun]; selection != nil {
			return selection.Obj()
		}
		return s.info.Uses[fun.Sel]
	}
	return nil
}

// reaches is whether node calls target, directly or through the package's own functions and methods it calls.
func (s *fakeScan) reaches(node ast.Node, target types.Object, decls map[types.Object]*ast.FuncDecl, seen map[types.Object]bool) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if found || !ok {
			return !found
		}
		object := s.callee(call)
		if object == nil {
			return true
		}
		if object == target {
			found = true
		} else if decl := decls[object]; decl != nil && decl.Body != nil && !seen[object] {
			seen[object] = true
			found = s.reaches(decl.Body, target, decls, seen)
		}
		return !found
	})
	return found
}

// heldFlow is what one function's variables and fields hold: the forward fixture's lane binary (bins) or a held
// command (holders); returning are the package's functions that return a held command.
type heldFlow struct {
	s                    *fakeScan
	laneBin              types.Object
	returning            map[types.Object]bool
	bins, holders        map[types.Object]bool
	assignedTo, assigned []ast.Expr // pairs: assignedTo[i] gets assigned[i]
}

// object is the variable or struct field expr names (nil for another expression).
func (h *heldFlow) object(expr ast.Expr) types.Object {
	switch node := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if object := h.s.info.Defs[node]; object != nil {
			return object
		}
		return h.s.info.Uses[node]
	case *ast.SelectorExpr:
		if selection := h.s.info.Selections[node]; selection != nil && selection.Kind() == types.FieldVal {
			return selection.Obj()
		}
	}
	return nil
}

// isLaneBin is whether expr is the forward fixture's laneBin (through any embedding) or a variable holding it.
func (h *heldFlow) isLaneBin(expr ast.Expr) bool {
	object := h.object(expr)
	return object != nil && (object == h.laneBin || h.bins[object])
}

// isHeld is whether expr is a held command: one made here, a call of a function returning one, or what holds one.
func (h *heldFlow) isHeld(expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	if call, ok := expr.(*ast.CallExpr); ok {
		return h.isHeldCall(call)
	}
	object := h.object(expr)
	return object != nil && h.holders[object]
}

// isHeldCall is whether call makes a held command: exec.Command or exec.CommandContext of the lane binary running
// wait, watch or `send ... --foreground`, or a call of a function of the package that returns one.
func (h *heldFlow) isHeldCall(call *ast.CallExpr) bool {
	if callee := h.s.callee(call); callee != nil && h.returning[callee] {
		return true
	}
	return h.isExecHeld(call)
}

// isExecHeld is the exec.Command or exec.CommandContext half of isHeldCall.
func (h *heldFlow) isExecHeld(call *ast.CallExpr) bool {
	fun, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := fun.X.(*ast.Ident)
	if !ok {
		return false
	}
	if name, ok := h.s.info.Uses[pkg].(*types.PkgName); !ok || name.Imported().Path() != "os/exec" {
		return false
	}
	offset := map[string]int{"Command": 0, "CommandContext": 1}
	skip, ok := offset[fun.Sel.Name]
	if !ok || len(call.Args) < skip+2 || !h.isLaneBin(call.Args[skip]) {
		return false
	}
	words := []string{}
	for _, arg := range call.Args[skip+1:] {
		if literal, ok := arg.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			word, _ := strconv.Unquote(literal.Value)
			words = append(words, word)
		} else {
			words = append(words, "")
		}
	}
	switch words[0] {
	case "wait", "watch":
		return true
	case "send":
		for _, word := range words[1:] {
			if word == "--foreground" {
				return true
			}
		}
	}
	return false
}

// flowOf is decl's flow: its assignments, `var` declarations and keyed struct literals, followed until nothing changes.
func (s *fakeScan) flowOf(decl *ast.FuncDecl, laneBin types.Object, returning map[types.Object]bool) *heldFlow {
	h := &heldFlow{s: s, laneBin: laneBin, returning: returning, bins: map[types.Object]bool{}, holders: map[types.Object]bool{}}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) == len(node.Rhs) {
				h.assignedTo, h.assigned = append(h.assignedTo, node.Lhs...), append(h.assigned, node.Rhs...)
			}
		case *ast.ValueSpec:
			if len(node.Names) == len(node.Values) {
				for i, name := range node.Names {
					h.assignedTo, h.assigned = append(h.assignedTo, name), append(h.assigned, node.Values[i])
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok {
				h.assignedTo, h.assigned = append(h.assignedTo, key), append(h.assigned, node.Value)
			}
		}
		return true
	})
	for changed := true; changed; {
		changed = false
		for i, to := range h.assignedTo {
			object := h.object(to)
			if object == nil {
				continue
			}
			if !h.bins[object] && h.isLaneBin(h.assigned[i]) {
				h.bins[object], changed = true, true
			}
			if !h.holders[object] && h.isHeld(h.assigned[i]) {
				h.holders[object], changed = true, true
			}
		}
	}
	return h
}

// heldRunProblems are the scanned package's breaches of the rule, as "file:line: why" (or why alone), sorted, and how
// many held commands made by exec it saw.
func (s *fakeScan) heldRunProblems() ([]string, int) {
	laneBin, startHeld, await := s.forwardObjects()
	var problems []string
	if laneBin == nil {
		return []string{"the forward fixture has no laneBin field: the guard needs updating"}, 0
	}
	if startHeld == nil || await == nil {
		problems = append(problems, "the forward fixture has no startHeld or awaitForwardedChildren method: a "+
			"background wait or watch on a forwarded lane must be started through startHeld, which waits for its "+
			"forwarded children (#531)")
	}
	decls := map[types.Object]*ast.FuncDecl{}
	var order []types.Object // decls in source order, for a stable scan
	for _, file := range s.files {
		for _, decl := range file.Decls {
			if d, ok := decl.(*ast.FuncDecl); ok && s.info.Defs[d.Name] != nil {
				decls[s.info.Defs[d.Name]] = d
				order = append(order, s.info.Defs[d.Name])
			}
		}
	}
	where := func(pos token.Pos) string {
		position := s.fset.Position(pos)
		return fmt.Sprintf("%s:%d", filepath.Base(position.Filename), position.Line)
	}
	// the functions that return a held command, until no other one does
	returning := map[types.Object]bool{}
	for changed := true; changed; {
		changed = false
		for _, object := range order {
			if returning[object] {
				continue
			}
			flow := s.flowOf(decls[object], laneBin, returning)
			ast.Inspect(decls[object].Body, func(n ast.Node) bool {
				if _, nested := n.(*ast.FuncLit); nested {
					return false // a closure's return is not the function's
				}
				if node, ok := n.(*ast.ReturnStmt); ok {
					for _, result := range node.Results {
						if flow.isHeld(result) {
							returning[object], changed = true, true
						}
					}
				}
				return true
			})
		}
	}
	commands := 0
	for _, object := range order {
		decl := decls[object]
		flow := s.flowOf(decl, laneBin, returning)
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if flow.isExecHeld(call) {
				commands++
			}
			fun, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if ok && fun.Sel.Name == "Start" && len(call.Args) == 0 && flow.isHeld(fun.X) {
				problems = append(problems, where(call.Pos())+": a forwarded wait or watch started in the "+
					"background by its own Start: start it with startHeld, which waits for its forwarded children "+
					"before the test's temporary directory goes (#531)")
			}
			return true
		})
	}
	if startHeld != nil && await != nil {
		decl := decls[startHeld]
		registered := false
		if decl != nil {
			ast.Inspect(decl.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return !registered
				}
				if fun, ok := call.Fun.(*ast.SelectorExpr); ok && fun.Sel.Name == "Cleanup" &&
					s.reaches(call.Args[0], await, decls, map[types.Object]bool{}) {
					registered = true
				}
				return !registered
			})
		}
		if !registered {
			problems = append(problems, "startHeld registers no cleanup that waits for the forwarded children "+
				"(awaitForwardedChildren): a test that never ends its run would race the temporary directory's "+
				"removal (#531)")
		}
		ended := 0
		for _, object := range order {
			decl := decls[object]
			if decl.Recv == nil || typeName(decl.Recv.List[0].Type) != "heldRun" {
				continue
			}
			ended++
			if !s.reaches(decl.Body, await, decls, map[types.Object]bool{}) {
				problems = append(problems, fmt.Sprintf("%s: (heldRun).%s ends the run without waiting for its "+
					"forwarded children (awaitForwardedChildren, #531)", where(decl.Pos()), object.Name()))
			}
		}
		if ended == 0 {
			problems = append(problems, "heldRun has no methods: nothing ends a held run")
		}
	}
	sort.Strings(problems)
	return problems, commands
}

// TestEveryBackgroundForwardedWaitIsWaitedForBeforeCleanup keeps a forwarded wait's or watch's child there from
// outliving its test (#531): a background `lane wait` or `watch` of the forward fixture is started only through
// startHeld, whose cleanup and every heldRun end wait until the forwarded children are gone.
func TestEveryBackgroundForwardedWaitIsWaitedForBeforeCleanup(t *testing.T) {
	problems, commands := scanPackage(t, ".").heldRunProblems()
	for _, problem := range problems {
		t.Error(problem)
	}
	if commands == 0 {
		t.Error("no `lane wait` or `watch` command of the forward fixture found: the guard scans nothing")
	}
}

// heldScanFixture is a synthetic package's common part: the forward fixture, its startHeld and heldRun as the real
// ones are shaped (ends that wait for the children), and a helper returning a held command.
const heldScanFixture = "package lane\n" +
	"import (\"context\"; \"os/exec\"; \"sync\"; \"testing\")\n" +
	"type forward struct{ t *testing.T; laneBin string }\n" +
	"type parentage struct{ *forward }\n" +
	"type holder struct{ cmd *exec.Cmd }\n" +
	"type heldRun struct{ f *forward; command *exec.Cmd; once sync.Once }\n" +
	"var _ context.Context\n"

// heldScanCases are the synthetic package's functions, one per line: which the guard must flag (a Start of a held
// command), which it must leave alone.
var heldScanCases = []struct {
	source  string
	flagged bool
}{
	{"func (f *forward) awaitForwardedChildren() {}", false},
	{"func (f *forward) startHeld(c *exec.Cmd) *heldRun { c.Start(); h := &heldRun{f: f, command: c}; f.t.Cleanup(func() { h.end() }); return h }", false},
	{"func (h *heldRun) end() { h.once.Do(func() { h.f.awaitForwardedChildren() }) }", false},
	{"func (h *heldRun) stop() { h.end() }", false},
	{"func (f *forward) heldCommand() *exec.Cmd { return exec.Command(f.laneBin, \"watch\", \"x\") }", false},
	{"func (f *forward) relayed() *exec.Cmd { c := f.heldCommand(); return c }", false},
	// left alone
	{"func okHeld(f *forward) { f.startHeld(exec.Command(f.laneBin, \"wait\", \"x\")) }", false},
	{"func okHelper(f *forward) { f.startHeld(f.heldCommand()) }", false},
	{"func okRun(f *forward) { exec.Command(f.laneBin, \"wait\", \"x\").Run() }", false},
	{"func okOther(f *forward) { exec.Command(f.laneBin, \"status\").Start() }", false},
	{"func okNoWait(f *forward) { exec.Command(f.laneBin, \"send\", \"x\", \"go\", \"--no-wait\").Start() }", false},
	{"func okElse(bin string) { exec.Command(bin, \"wait\", \"x\").Start() }", false},
	{"func okClosure(f *forward) func() *exec.Cmd { return func() *exec.Cmd { return exec.Command(\"sleep\", \"1\") } }", false},
	// flagged
	{"func inline(f *forward) { exec.Command(f.laneBin, \"wait\", \"x\").Start() }", true},
	{"func paren(f *forward) { (exec.Command(f.laneBin, \"wait\", \"x\")).Start() }", true},
	{"func assigned(f *forward) { w := exec.Command(f.laneBin, \"watch\", \"x\"); w.Start() }", true},
	{"func declared(f *forward) { var w = exec.Command(f.laneBin, \"wait\", \"x\"); w.Start() }", true},
	{"func later(f *forward) { var w *exec.Cmd; w = exec.Command(f.laneBin, \"wait\", \"x\"); w.Start() }", true},
	{"func aliasCmd(f *forward) { w := exec.Command(f.laneBin, \"wait\", \"x\"); w2 := w; w2.Start() }", true},
	{"func field(f *forward, s *holder) { s.cmd = exec.Command(f.laneBin, \"watch\", \"x\"); s.cmd.Start() }", true},
	{"func keyed(f *forward) { s := holder{cmd: exec.Command(f.laneBin, \"watch\", \"x\")}; s.cmd.Start() }", true},
	{"func withContext(f *forward, ctx context.Context) { exec.CommandContext(ctx, f.laneBin, \"wait\", \"x\").Start() }", true},
	{"func aliasBin(f *forward) { bin := f.laneBin; exec.Command(bin, \"wait\", \"x\").Start() }", true},
	{"func varBin(f *forward) { var bin = f.laneBin; c := exec.Command(bin, \"watch\", \"x\"); c.Start() }", true},
	{"func embedded(p *parentage) { exec.Command(p.laneBin, \"watch\", \"x\").Start() }", true},
	{"func sent(f *forward) { exec.Command(f.laneBin, \"send\", \"x\", \"go\", \"--foreground\").Start() }", true},
	{"func helper(f *forward) { f.heldCommand().Start() }", true},
	{"func helperAssigned(f *forward) { w := f.relayed(); w.Start() }", true},
}

// TestTheHeldRunScanFindsEachBreak runs the guard on synthetic packages: each way a held command is started by its own
// Start is flagged (heldScanCases), and so are a startHeld whose cleanup, or a heldRun method that, never waits for
// the forwarded children, and a fixture with no startHeld.
func TestTheHeldRunScanFindsEachBreak(t *testing.T) {
	t.Run("starts", func(t *testing.T) {
		dir := t.TempDir()
		lines := strings.Count(heldScanFixture, "\n")
		source := heldScanFixture
		var want []string
		for _, test := range heldScanCases {
			source += test.source + "\n"
			lines++
			if test.flagged {
				want = append(want, fmt.Sprintf("a_test.go:%d", lines))
			}
		}
		writeText(t, filepath.Join(dir, "a_test.go"), source)
		writeText(t, filepath.Join(dir, "b_test.go"), "package lane\nimport x \"os/exec\"\n"+
			"func renamed(f *forward) { x.Command(f.laneBin, \"wait\", \"y\").Start() }\n") // 3: a renamed import
		want = append(want, "b_test.go:3")
		sort.Strings(want)
		problems, commands := scanPackage(t, dir).heldRunProblems()
		var got []string
		for _, problem := range problems {
			site, _, _ := strings.Cut(problem, ": ")
			got = append(got, site)
		}
		sort.Strings(got)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("flagged %v, want %v; problems:\n%s", got, want, strings.Join(problems, "\n"))
		}
		if commands == 0 {
			t.Error("no held command counted")
		}
	})
	t.Run("ends", func(t *testing.T) {
		dir := t.TempDir()
		writeText(t, filepath.Join(dir, "a_test.go"), heldScanFixture+
			"func (f *forward) awaitForwardedChildren() {}\n"+
			"func (f *forward) startHeld(c *exec.Cmd) *heldRun { h := &heldRun{f: f, command: c}; f.t.Cleanup(func() { h.kill() }); return h }\n"+
			"func (h *heldRun) kill() { h.command.Process.Kill() }\n"+ // 10: no wait
			"func (h *heldRun) stop() { h.kill() }\n"+ // 11: no wait
			"func (h *heldRun) wait() { h.command.Wait(); h.f.awaitForwardedChildren() }\n") // waits
		problems, _ := scanPackage(t, dir).heldRunProblems()
		want := []string{
			"a_test.go:10: (heldRun).kill ends the run without waiting for its forwarded children (awaitForwardedChildren, #531)",
			"a_test.go:11: (heldRun).stop ends the run without waiting for its forwarded children (awaitForwardedChildren, #531)",
			"startHeld registers no cleanup that waits for the forwarded children (awaitForwardedChildren): a test that " +
				"never ends its run would race the temporary directory's removal (#531)",
		}
		if strings.Join(problems, "\n") != strings.Join(want, "\n") {
			t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("no startHeld", func(t *testing.T) {
		dir := t.TempDir()
		writeText(t, filepath.Join(dir, "a_test.go"), heldScanFixture+
			"func inline(f *forward) { exec.Command(f.laneBin, \"wait\", \"x\").Start() }\n") // 8
		problems, _ := scanPackage(t, dir).heldRunProblems()
		if len(problems) != 2 || !strings.HasPrefix(problems[0], "a_test.go:8: ") ||
			!strings.HasPrefix(problems[1], "the forward fixture has no startHeld") {
			t.Error(problems)
		}
	})
}
