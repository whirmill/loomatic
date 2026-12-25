package lane

// The background runs of a forwarded wait or watch (#531): box2's `lane forwarded` child of a held wait or watch ends
// on its own once its caller here is gone, still writing into peer-state as it goes (its .remote-pid markers, its
// scratch), so a test that ended its caller and not that child raced TempDir's removal ("directory not empty"). A test
// starts such a run only through startHeld, whose cleanup (registered after newForward's temporary directory, so run
// before its removal) and every end of whose heldRun wait for the forwarded children (awaitForwardedChildren). Checked
// on the package's own source, type-checked (scanPackage): a run spawned through spawnProgram is not one of these (its
// stop waits for its whole session).

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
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
	switch fun := call.Fun.(type) {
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

// heldRunProblems are the scanned package's breaches of the rule, as "file:line: why", sorted, and how many
// background-capable wait or watch commands of the forward fixture it saw.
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
	for _, file := range s.files {
		for _, decl := range file.Decls {
			if d, ok := decl.(*ast.FuncDecl); ok && s.info.Defs[d.Name] != nil {
				decls[s.info.Defs[d.Name]] = d
			}
		}
	}
	where := func(pos token.Pos) string {
		position := s.fset.Position(pos)
		return fmt.Sprintf("%s:%d", filepath.Base(position.Filename), position.Line)
	}
	// isHeldCommand: exec.Command(<a forward>.laneBin, "wait" or "watch", ...)
	isHeldCommand := func(expr ast.Expr) bool {
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return false
		}
		fun, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || fun.Sel.Name != "Command" {
			return false
		}
		if pkg, ok := fun.X.(*ast.Ident); !ok || pkg.Name != "exec" {
			return false
		}
		bin, ok := call.Args[0].(*ast.SelectorExpr)
		if !ok || s.info.Selections[bin] == nil || s.info.Selections[bin].Obj() != laneBin {
			return false
		}
		literal, ok := call.Args[1].(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return false
		}
		mode, _ := strconv.Unquote(literal.Value)
		return mode == "wait" || mode == "watch"
	}
	commands := 0
	for _, decl := range decls {
		held := map[types.Object]bool{} // the function's variables that hold such a command
		ast.Inspect(decl, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.AssignStmt:
				for i, rhs := range node.Rhs {
					if i < len(node.Lhs) && isHeldCommand(rhs) {
						commands++
						if ident, ok := node.Lhs[i].(*ast.Ident); ok {
							if object := s.info.Defs[ident]; object != nil {
								held[object] = true
							} else if object := s.info.Uses[ident]; object != nil {
								held[object] = true
							}
						}
					}
				}
			case *ast.CallExpr:
				fun, ok := node.Fun.(*ast.SelectorExpr)
				if !ok || fun.Sel.Name != "Start" {
					return true
				}
				started := isHeldCommand(fun.X)
				if ident, ok := fun.X.(*ast.Ident); ok && held[s.info.Uses[ident]] {
					started = true
				}
				if started {
					problems = append(problems, where(node.Pos())+": a forwarded wait or watch started in the "+
						"background by its own Start: start it with startHeld, which waits for its forwarded children "+
						"before the test's temporary directory goes (#531)")
				}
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
		for object, decl := range decls {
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
