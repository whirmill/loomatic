package hconfig

// test_retired_hooks.py: the merger's managed entries rule (DropHookMatching), and the retired lane authority
// guard's always-allow stub, which answers the sessions started before the sync that dropped the guard's hook (#167).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// foregroundAdvice is the foreground advice hook command as the last sync that managed it wrote it (main 9a207a7),
// for a home at /HOME (@HARNESS@: claude or codex): a frozen literal, never derived from the production helpers.
const foregroundAdvice = "[ -f '/HOME/.local/lib/mux/foreground_advice.py' ] || exit 0; p=$(cat) || exit 0; case \"$p\" in " +
	"*docker*|*podman*|*ssh*|*scp*|*rsync*|*mosh*|*rex*|*brew*|*npm*|*pnpm*|*yarn*|*uv*|*pip*|*bootstrap*|*pytest*|" +
	"*py.test*|*check_all*|*curl*|*wget*|*clone*) ;; *) exit 0;; esac; if [ -f '/HOME/.local/lib/loomatic/python3' ] " +
	"&& [ -x '/HOME/.local/lib/loomatic/python3' ]; then py='/HOME/.local/lib/loomatic/python3'; else py=python3; fi; " +
	"printf '%s' \"$p\" | \"$py\" -I '/HOME/.local/lib/mux/foreground_advice.py' @HARNESS@ 2>/dev/null; exit 0"

func advice(home, kind string) *py.Object {
	command := strings.ReplaceAll(strings.ReplaceAll(foregroundAdvice, "@HARNESS@", kind), "/HOME", home)
	return py.NewObject("type", "command", "command", command, "timeout", int64(5))
}

func jsonValue(t *testing.T, text string) any {
	t.Helper()
	value, err := py.Loads(text)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

var (
	localBefore = `{"matcher": "^Edit$", "hooks": [{"type": "command", "command": "local-before"}]}`
	localAfter  = `{"matcher": "^Write$", "hooks": [{"type": "command", "command": "local-after"}]}`
	first       = `{"type": "command", "command": "local-first", "timeout": 3}`
	last        = `{"type": "command", "command": "local-last"}`
	scripts     = []string{".local/lib/mux/foreground_advice.py", laneGuard}
)

func realHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home
}

// synced is hooks without the managed invocations of scripts, and what the rule reported.
func synced(home, kind string, hooks any) (*py.Object, string) {
	var reports []string
	var paths []string
	for _, script := range scripts {
		paths = append(paths, filepath.Join(home, script))
	}
	kept := DropHookMatching(hooks, paths, home, nil, kind+" hooks", func(text string) {
		reports = append(reports, "warning: "+text)
	})
	return kept.(*py.Object), strings.Join(reports, "\n")
}

func group(matcher string, hooks ...any) *py.Object {
	object := py.NewObject()
	if matcher != "" {
		object.Set("matcher", matcher)
	}
	return object.Set("hooks", hooks)
}

func TestEveryManagedFormOfTheRetiredScriptGoes(t *testing.T) {
	home := realHome(t)
	for _, kind := range []string{"claude", "codex"} {
		groups := []any{jsonValue(t, localBefore), group("^Bash$", advice(home, kind)), jsonValue(t, localAfter),
			group("^Bash$", advice(home, kind))}
		hooks, reported := synced(home, kind, py.NewObject("PreToolUse", groups))
		if strings.Contains(py.MustDumps(hooks, py.DumpOptions{}), "foreground_advice") {
			t.Errorf("%s: a managed form stayed", kind)
		}
		if !py.Equal(hooks.Value("PreToolUse"), jsonValue(t, "["+localBefore+", "+localAfter+"]")) {
			t.Errorf("%s: %s", kind, py.Repr(hooks))
		}
		if strings.Contains(reported, "foreground_advice") {
			t.Errorf("%s: reported %q", kind, reported)
		}
	}
}

func TestUnrelatedHooksMatchersKeysAndOrderStay(t *testing.T) {
	home := realHome(t)
	for _, kind := range []string{"claude", "codex"} {
		mixed := py.NewObject("matcher", "^(Bash|Edit)$", "description", "mine",
			"hooks", []any{jsonValue(t, first), advice(home, kind), jsonValue(t, last)})
		hooks, _ := synced(home, kind, py.NewObject(
			"PreToolUse", []any{jsonValue(t, localBefore), mixed, jsonValue(t, localAfter)},
			"Stop", []any{group("", jsonValue(t, last))}))
		want := jsonValue(t, "["+localBefore+`, {"matcher": "^(Bash|Edit)$", "description": "mine", "hooks": [`+
			first+", "+last+"]}, "+localAfter+"]")
		if !py.Equal(hooks.Value("PreToolUse"), want) {
			t.Errorf("%s: %s", kind, py.Repr(hooks.Value("PreToolUse")))
		}
		// the description stays in its place
		if keys := hooks.Value("PreToolUse").([]any)[1].(*py.Object).Keys(); strings.Join(keys, ",") != "matcher,description,hooks" {
			t.Errorf("%s: keys %v", kind, keys)
		}
		if !py.Equal(hooks.Value("Stop"), jsonValue(t, `[{"hooks": [`+last+`]}]`)) {
			t.Errorf("%s: Stop %s", kind, py.Repr(hooks.Value("Stop")))
		}
	}
}

func TestEmptiedGroupsAndEventsGo(t *testing.T) {
	home := realHome(t)
	for _, kind := range []string{"claude", "codex"} {
		hooks, _ := synced(home, kind, py.NewObject(
			"PostToolUse", []any{group("^Bash$", advice(home, kind)), group("", advice(home, kind))},
			"Stop", []any{group("", jsonValue(t, last))}))
		if hooks.Has("PostToolUse") {
			t.Errorf("%s: the emptied event stayed", kind)
		}
		if !py.Equal(hooks.Value("Stop"), jsonValue(t, `[{"hooks": [`+last+`]}]`)) {
			t.Errorf("%s: Stop %s", kind, py.Repr(hooks.Value("Stop")))
		}
	}
}

func TestAnEditedInvocationStaysAndIsReported(t *testing.T) {
	home := realHome(t)
	for _, kind := range []string{"claude", "codex"} {
		teed := advice(home, kind)
		teed.Set("command", py.Text(teed.Value("command"))+" | tee '/tmp/my-advice.log'")
		edited := []any{
			group("^Bash$", py.NewObject("type", "command", "command",
				"python3 ~/.local/lib/mux/foreground_advice.py "+kind)),
			group("^Bash$", teed),
		}
		hooks, reported := synced(home, kind, py.NewObject("PreToolUse", edited))
		if !py.Equal(hooks.Value("PreToolUse"), edited) {
			t.Errorf("%s: %s", kind, py.Repr(hooks))
		}
		var lines []string
		for _, line := range strings.Split(reported, "\n") {
			if strings.Contains(line, "foreground_advice.py") {
				lines = append(lines, line)
			}
		}
		if len(lines) != 2 {
			t.Fatalf("%s: %q", kind, reported)
		}
		for _, line := range lines {
			if !strings.Contains(line, "PreToolUse runs foreground_advice.py in a form no sync wrote") ||
				strings.Contains(line, "tee") {
				t.Errorf("%s: %q", kind, line)
			}
		}
	}
}

// Only the interpreter link of the hook's own home makes a managed invocation: a quoted interpreter elsewhere that
// merely ends like one is the user's edit, kept and reported, for each retired script alike.
func TestAnotherAbsoluteInterpreterIsAnEditedInvocation(t *testing.T) {
	home := realHome(t)
	elsewhere := "/opt/.local/lib/loomatic/python3"
	guard := "'" + elsewhere + "' -I '" + home + "/.local/lib/mux/lane_authority.py' check"
	for _, kind := range []string{"claude", "codex"} {
		retired := advice(home, kind)
		retired.Set("command", strings.ReplaceAll(py.Text(retired.Value("command")),
			home+"/.local/lib/loomatic/python3", elsewhere))
		edited := []any{group("^Bash$", retired), group("^Bash$", py.NewObject("type", "command", "command", guard))}
		hooks, reported := synced(home, kind, py.NewObject("PreToolUse", edited))
		if !hooks.Has("PreToolUse") {
			t.Fatalf("%s: the edited invocations' event went", kind)
		}
		var kept []any
		for _, item := range hooks.Value("PreToolUse").([]any) {
			for _, mine := range edited {
				if py.Equal(item, mine) {
					kept = append(kept, item)
				}
			}
		}
		if !py.Equal(kept, edited) {
			t.Errorf("%s: kept %s", kind, py.Repr(kept))
		}
		if strings.Count(reported, "PreToolUse runs foreground_advice.py in a form no sync wrote") != 1 ||
			strings.Count(reported, "PreToolUse runs lane_authority.py in a form no sync wrote") != 1 {
			t.Errorf("%s: %q", kind, reported)
		}
		if strings.Contains(reported, "/opt/") {
			t.Errorf("%s: the report names the command", kind)
		}
	}
}

// The lane authority guard retired (#167): the rule drops its hook in every form a sync wrote.
func TestEveryFormASyncWroteOfTheGuardsHookGoes(t *testing.T) {
	home := realHome(t)
	for _, kind := range []string{"claude", "codex"} {
		lastGroup := laneGuardHooks(home, kind).Value("PreToolUse").(*py.Object)
		lastHook := lastGroup.Value("hooks").([]any)[0].(*py.Object)
		current := py.Text(lastHook.Value("command"))
		commands := append([]string{current}, earlierCommands(home, current)...)
		if len(commands) <= 3 {
			t.Fatalf("%s: only %d forms", kind, len(commands))
		}
		groups := []any{jsonValue(t, localBefore)}
		for _, command := range commands {
			groups = append(groups, lastGroup.Copy().Set("hooks", []any{lastHook.Copy().Set("command", command)}))
		}
		groups = append(groups, jsonValue(t, localAfter))
		hooks, reported := synced(home, kind, py.NewObject("PreToolUse", groups))
		if strings.Contains(py.MustDumps(hooks, py.DumpOptions{}), "lane_authority") {
			t.Errorf("%s: a form of the guard's hook stayed", kind)
		}
		if !py.Equal(hooks.Value("PreToolUse"), jsonValue(t, "["+localBefore+", "+localAfter+"]")) {
			t.Errorf("%s: %s", kind, py.Repr(hooks))
		}
		if strings.Contains(reported, "lane_authority") {
			t.Errorf("%s: reported %q", kind, reported)
		}
	}
}

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// checkout is the repository root above the package directory (fixture.Checkout, which this package's in-package
// tests cannot import: the fixture builder imports packages that import hconfig).
func checkout(t *testing.T) string {
	t.Helper()
	dir, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(dir, "installer/manifest.toml")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			t.Fatal("no checkout above the working directory")
		}
		dir = filepath.Dir(dir)
	}
}
