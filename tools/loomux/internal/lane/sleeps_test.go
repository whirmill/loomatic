package lane

// The lane tests' sleeps (#506, the window audit of #477's note): a fixed time.Sleep in a test file says why it sleeps,
// in a comment of the form "sleep <class>: <reason>" on its line or in the comment lines right above it, its class one
// that a sleep may stand for. A sleep that stands for an ordering (the test waits for something to have happened)
// waits on the record or marker that event leaves instead, so that it neither flakes under load (#425) nor idles: the
// one class an ordering has, unmarked, says that its event leaves none yet. Read from the package's own test files; a call inside a string literal (a scanned fixture) is not code.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// sleepClasses are what a fixed sleep in a lane test may stand for.
var sleepClasses = map[string]string{
	"mtime":   "a later write must get a later modification time (the file system's one-second granularity)",
	"poll":    "the interval of a loop that checks its condition again until a deadline",
	"absence": "a window ruling out an event that would have come by now: the test synchronized on what causes it",
	"bound":   "the duration is the behavior under test: it outlasts, or stays within, a bound of lane's",
	"fake":    "a fake program's scripted delay or hang, standing in for a slow or stuck tool",
	"virtual": "a synctest bubble's clock: no real time passes",
	// the audit's residue (#506): an ordering not moved onto its event yet, listed as a follow-up
	"unmarked": "an ordering whose event leaves no record or marker this test waits on yet (an audit follow-up)",
}

// sleepReason matches a comment line that says why a sleep sleeps.
var sleepReason = regexp.MustCompile(`^sleep ([a-z]+): \S`)

// unexplainedSleeps are the time.Sleep calls of dir's test files that say no reason of a known class, as
// "file:line: why", sorted.
func unexplainedSleeps(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no test files in %s: %v", dir, err)
	}
	var found []string
	fset := token.NewFileSet()
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		timeName := ""
		for _, spec := range file.Imports {
			if strings.Trim(spec.Path.Value, `"`) == "time" {
				timeName = "time"
				if spec.Name != nil {
					timeName = spec.Name.Name
				}
			}
		}
		if timeName == "" || timeName == "_" {
			continue
		}
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(source), "\n")
		comments := map[int][]string{} // a line -> the text of the comments on it
		for _, group := range file.Comments {
			for _, comment := range group.List {
				text := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(comment.Text, "//"), "/*"), "*/")
				line := fset.Position(comment.Pos()).Line
				comments[line] = append(comments[line], strings.TrimSpace(text))
			}
		}
		// a sleep's reasons: the comments on its line, and those of the comment lines right above it
		reasonsOf := func(line int) []string {
			found := append([]string{}, comments[line]...)
			for above := line - 1; above > 0 && strings.HasPrefix(strings.TrimSpace(lines[above-1]), "//"); above-- {
				found = append(found, comments[above]...)
			}
			return found
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fun, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || fun.Sel.Name != "Sleep" {
				return true
			}
			if receiver, ok := fun.X.(*ast.Ident); !ok || receiver.Name != timeName {
				return true
			}
			position := fset.Position(call.Pos())
			if why := sleepWhy(reasonsOf(position.Line)); why != "" {
				found = append(found, fmt.Sprintf("%s:%d: %s", filepath.Base(position.Filename), position.Line, why))
			}
			return true
		})
	}
	sort.Strings(found)
	return found
}

// sleepWhy is why lines (the comments a sleep's line has) say no reason of a known class ("" when they do).
func sleepWhy(lines []string) string {
	var unknown []string
	for _, line := range lines {
		match := sleepReason.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		if sleepClasses[match[1]] != "" {
			return ""
		}
		unknown = append(unknown, match[1])
	}
	if len(unknown) > 0 {
		return fmt.Sprintf("class %q is not one a sleep may stand for", strings.Join(unknown, ", "))
	}
	return "no \"sleep <class>: <reason>\" comment"
}

func sleepClassNames() string {
	var names []string
	for name := range sleepClasses {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// TestEveryTestSleepSaysWhy keeps the lane tests' fixed sleeps explained (#506): each time.Sleep carries a
// "sleep <class>: <reason>" comment on its line or in the comment lines right above it, its class one of sleepClasses. A sleep that
// stands for an ordering (an event that must have happened by then) waits on the event's record or marker instead.
func TestEveryTestSleepSaysWhy(t *testing.T) {
	for _, site := range unexplainedSleeps(t, ".") {
		t.Errorf("%s: say why it sleeps (\"// sleep <class>: <reason>\", a class of %s), or wait on the record or "+
			"marker of the event it stands for", site, sleepClassNames())
	}
}

// TestTheSleepScanNeedsAKnownClassOnTheSleepsLine checks the scan on a package of its own: a sleep explained on its
// line or in the comment lines right above passes; one with no comment, a comment that is no reason, a reason past a
// blank line, the line above's trailing comment, or an ordering (no such class) does not; an aliased time import is followed, and a sleep in a string literal is not code.
func TestTheSleepScanNeedsAKnownClassOnTheSleepsLine(t *testing.T) {
	dir := t.TempDir()
	writeText(t, filepath.Join(dir, "a_test.go"), "package lane\n"+
		"import (\"testing\"; \"time\")\n"+
		"func TestA(t *testing.T) {\n"+
		"\ttime.Sleep(time.Second) // sleep mtime: a later mtime\n"+ // 4: explained on its line
		"\t// sleep fake: a slow tool\n"+
		"\ttime.Sleep(time.Second)\n"+ // 6: explained just above
		"\ttime.Sleep(time.Second)\n"+ // 7: no comment
		"\ttime.Sleep(time.Second) // the watch armed by now\n"+ // 8: no reason
		"\ttime.Sleep(time.Second) // sleep ordering: the watch armed by now\n"+ // 9: no such class
		"\t// sleep poll: too far\n"+
		"\n"+
		"\ttime.Sleep(time.Second)\n"+ // 12: two lines up
		"\t/* sleep absence: a block comment */ time.Sleep(time.Second)\n"+ // 13: explained on its line
		"\t_ = \"time.Sleep(time.Second)\"\n"+ // a string, not a call
		"\ttime.Sleep(time.Second) // sleep virtual: a bubble's clock\n"+ // 15: explained on its line
		"\ttime.Sleep(time.Second)\n"+ // 16: the trailing comment above is line 15's
		"}\n")
	writeText(t, filepath.Join(dir, "b_test.go"), "package lane\n"+
		"import (\"testing\"; clock \"time\")\n"+
		"func TestB(t *testing.T) {\n"+
		"\tclock.Sleep(clock.Second)\n"+ // 4: an aliased import
		"\t// several lines,\n"+
		"\t// sleep bound: the last of them\n"+
		"\tclock.Sleep(clock.Second)\n"+ // 7: explained by its group
		"}\n")
	writeText(t, filepath.Join(dir, "c_test.go"), "package lane\n"+
		"import \"testing\"\n"+
		"type fake struct{}\n"+
		"func (fake) Sleep(int) {}\n"+
		"func TestC(t *testing.T) { var time fake; time.Sleep(1) }\n") // no time import: not the time package
	got := unexplainedSleeps(t, dir)
	want := []string{
		`a_test.go:12: no "sleep <class>: <reason>" comment`,
		`a_test.go:16: no "sleep <class>: <reason>" comment`,
		`a_test.go:7: no "sleep <class>: <reason>" comment`,
		`a_test.go:8: no "sleep <class>: <reason>" comment`,
		`a_test.go:9: class "ordering" is not one a sleep may stand for`,
		`b_test.go:4: no "sleep <class>: <reason>" comment`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
