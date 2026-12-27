package hconfig_test

// The former installer/tests/test_python_hygiene.py (UpgradeTests): a sync replaces the hook commands every earlier
// form wrote with exactly one managed group per event, beside local groups; a second sync changes nothing.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// Hook commands exactly as a sync before the hooks' interpreter moved (commit 2a169b9) wrote them, frozen here as
// literals for a home at /HOME (@MISSING@: its missing-interpreter line; @HARNESS@: claude or codex), never derived
// from the production helpers or the hook fixtures: the templates of the pre-rename forms below (preRename).
const (
	preMoveGuard = `[ -f '/HOME/.local/lib/mux/lane_authority.py' ] || exit 0; p=$(cat); ` +
		`case "${DOTFILES_LANE:+L}:$p" in ` +
		`L:*push*|L:*send-pack*|L:*merge*|L:*forge*task*|L:*kubectl*|L:*helm*|L:*\\u0026*) ` +
		`[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || ` +
		`{ [ -n "${DOTFILES_LANE:-}" ] || exit 0; printf '%s\n' '@MISSING@' >&2; exit 2; }; ` +
		`printf '%s' "$p" | '/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_authority.py' @HARNESS@;; ` +
		`*\&*) printf '%s\n' "$p" | grep -qE '(^|[^&><|;])&([^&>]|$)' || exit 0; ` +
		`[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || ` +
		`{ [ -n "${DOTFILES_LANE:-}" ] || exit 0; printf '%s\n' '@MISSING@' >&2; exit 2; }; ` +
		`printf '%s' "$p" | '/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_authority.py' @HARNESS@;; ` +
		`esac`
	preMoveSession = `[ -n "${DOTFILES_LANE:-}" ] && [ -f '/HOME/.local/lib/mux/lane_session.py' ] && ` +
		`[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || exit 0; ` +
		`'/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_session.py' codex >/dev/null 2>&1; exit 0`

	// The commands a sync after the interpreter moved but before the lane's rename (main before PR #160) wrote: the
	// preMove* commands on HookPython with its missing-interpreter line, their lane marker still DOTFILES_LANE alone;
	// and the root notifier's commands, which never named an interpreter. Frozen literals too.
	preRenameMissing = "Loomatic: no Python 3.11+ recorded at /HOME/.local/lib/loomatic/python3 (the interpreter of the " +
		"managed hooks): rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic " +
		"checkout with Python 3.11+ to record it, or restore the link alone: mkdir -p /HOME/.local/lib/loomatic && ln " +
		"-sfn <absolute path of a Python 3.11+> /HOME/.local/lib/loomatic/python3"
	preRenameNotify = `[ -z "${DOTFILES_LANE:-}" ] && [ -f '/HOME/.local/lib/mux/mux_notify.py' ] && ` +
		`grep -qE '^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true' ` +
		`"${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml" 2>/dev/null || exit 0; ` +
		`python3 '/HOME/.local/lib/mux/mux_notify.py' hook @HARNESS@ >/dev/null 2>&1; exit 0`
)

// preRename is a preMove* (or preRenameNotify) command as a sync before the lane's rename wrote it for home.
func preRename(template, home, harness string) string {
	command := strings.NewReplacer("@MISSING@", preRenameMissing, "@HARNESS@", harness).Replace(template)
	command = strings.ReplaceAll(command, "/HOME/.local/lib/dotfiles/python3", "/HOME/.local/lib/loomatic/python3")
	return strings.ReplaceAll(command, "/HOME", home)
}

// preFailClosed is a preMoveGuard or preRenameNotify command as a sync after the lane's rename but before the lane
// guard failed closed wrote it: the pre-rename command with the combined lane marker.
func preFailClosed(template, home, harness string) string {
	return strings.NewReplacer(
		`p=$(cat); case "${DOTFILES_LANE:+L}:$p" in`, `p=$(cat); lane=${LOOMATIC_LANE:-${DOTFILES_LANE:-}}; case "${lane:+L}:$p" in`,
		`"${DOTFILES_LANE:-}"`, `"${LOOMATIC_LANE:-${DOTFILES_LANE:-}}"`).Replace(preRename(template, home, harness))
}

// dropped is whether sync's managed entries rule removes group, a matcher group a sync wrote running script
// (home-relative), whole.
func dropped(home string, group *py.Object, script string) bool {
	result := hconfig.DropHookMatching(py.NewObject("Event", []any{group}), []string{filepath.Join(home, script)}, home,
		nil, "", func(string) {})
	return py.Equal(result, py.NewObject())
}

// inForm is group with each hook command as form (an earlier form of the hook fixtures) gives it.
func inForm(group any, form func(string) string) *py.Object {
	out := py.DeepCopy(group).(*py.Object)
	for _, hook := range py.Iter(out.Value("hooks")) {
		entry := py.Dict(hook)
		entry.Set("command", form(py.Str(entry.Value("command"))))
	}
	return out
}

func group(command string, timeout int64, matcher string, extra ...any) *py.Object {
	hook := py.NewObject("type", "command", "command", command, "timeout", timeout)
	for index := 0; index+1 < len(extra); index += 2 {
		hook.Set(extra[index].(string), extra[index+1])
	}
	if matcher == "" {
		return py.NewObject("hooks", []any{hook})
	}
	return py.NewObject("matcher", matcher, "hooks", []any{hook})
}

var localGroup = py.NewObject("hooks", []any{py.NewObject("type", "command", "command", "local-hook")})

func bashLocal() *py.Object {
	return py.NewObject("matcher", "^Bash$", "hooks", py.DeepCopy(localGroup.Value("hooks")))
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(py.MustDumps(value, py.DumpOptions{})), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commands is event -> the hook commands of path's hooks, in order.
func commands(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	hooks := py.Dict(py.Get(loaded, "hooks"))
	for _, event := range hooks.Keys() {
		out[event] = []string{}
		for _, matcher := range py.Iter(hooks.Value(event)) {
			for _, hook := range py.Iter(py.Get(matcher, "hooks")) {
				out[event] = append(out[event], py.Str(py.Get(hook, "command")))
			}
		}
	}
	return out
}

// must is value, a test failure (a panic) on err.
func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func firstCommand(hooks *py.Object, event string) string {
	return py.Str(py.Get(py.Iter(py.Get(hooks.Value(event), "hooks"))[0], "command"))
}

// syncTwice installs components twice on home (the second sync changes nothing).
func syncTwice(t *testing.T, home string, components ...string) {
	t.Helper()
	a := newApp(t, home, nil)
	for range 2 {
		if err := a.ApplyInstall(components, true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEngramSyncReplacesTheBarePython3HookWithExactlyOne(t *testing.T) {
	h := newHygiene(t)
	repo := fixtureRepo(t)
	settings, codex := filepath.Join(h.home, ".claude/settings.json"), filepath.Join(h.home, ".codex/hooks.json")
	old := map[string]*py.Object{}
	for _, name := range []string{"claude", "codex"} {
		old[name] = group(must(engramcfg.FormerHookCommand(h.home, name)), 30, "")
	}
	writeJSON(t, settings, py.NewObject("hooks", py.NewObject("SessionStart", []any{localGroup, old["claude"]},
		"PostCompact", []any{old["claude"]})))
	writeJSON(t, codex, py.NewObject("hooks", py.NewObject("SessionStart", []any{old["codex"]})))
	for _, write := range must(engramcfg.Plan(repo, h.home, false)) {
		if err := os.MkdirAll(filepath.Dir(write.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(write.Path, write.Content, write.Mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(write.Path, write.Mode); err != nil {
			t.Fatal(err)
		}
	}
	claude := must(engramcfg.HookCommand(h.home, "claude"))
	if got := commands(t, settings); !reflect.DeepEqual(got, map[string][]string{
		"SessionStart": {"local-hook", claude}, "PostCompact": {claude}}) {
		t.Errorf("claude %v", got)
	}
	if got := commands(t, codex); !reflect.DeepEqual(got, map[string][]string{
		"SessionStart": {must(engramcfg.HookCommand(h.home, "codex"))}}) {
		t.Errorf("codex %v", got)
	}
	if writes := must(engramcfg.Plan(repo, h.home, false)); len(writes) != 0 {
		t.Errorf("a second sync changes something: %d writes", len(writes))
	}
}

// Review of PR #160 (codex 2, gemini S2; PR-A2 folded in): the lane session and root notifier groups a sync before the
// rename wrote (lane marker DOTFILES_LANE alone, preRename*) are replaced by the current ones, never doubled, beside
// local groups; Engram's are untouched; a second sync changes nothing. The guard's (retired, #167) is still a managed
// invocation under the rule, though no sync drops it any more (stage 8c).
func TestAHomeSyncedBeforeTheLaneRenameEndsWithOneManagedGroupPerEvent(t *testing.T) {
	h := newHygiene(t)
	home := h.home
	old := map[string]*py.Object{
		"claude_guard":      group(preRename(preMoveGuard, home, "claude"), 15, "^Bash$"),
		"codex_guard":       group(preRename(preMoveGuard, home, "codex"), 15, "^Bash$", "onFailure", "block"),
		"codex_session":     group(preRename(preMoveSession, home, ""), 10, ""),
		"claude_ask":        group(preRename(preRenameNotify, home, "claude"), 10, "^AskUserQuestion$"),
		"claude_permission": group(preRename(preRenameNotify, home, "claude"), 10, "permission_prompt"),
	}
	// Exactly what that sync wrote is a managed invocation sync drops (the managed entries rule).
	for name, script := range map[string]string{"claude_guard": hconfig.LaneGuardFixture,
		"codex_guard": hconfig.LaneGuardFixture, "codex_session": hconfig.LaneSession,
		"claude_ask": hconfig.Notifier, "claude_permission": hconfig.Notifier} {
		if !dropped(home, old[name], script) {
			t.Errorf("%s is not dropped", name)
		}
	}
	engram := must(engramcfg.HookCommand(home, "claude"))
	engramGroup := group(engram, 30, "^(startup|resume|clear|compact)$")
	settings, codex := filepath.Join(home, ".claude/settings.json"), filepath.Join(home, ".codex/hooks.json")
	writeJSON(t, settings, py.NewObject("hooks", py.NewObject(
		"PreToolUse", []any{bashLocal(), old["claude_ask"]},
		"Notification", []any{old["claude_permission"]}, "SessionStart", []any{engramGroup, localGroup})))
	writeJSON(t, codex, py.NewObject("hooks", py.NewObject("PreToolUse", []any{localGroup},
		"SessionStart", []any{old["codex_session"]})))
	installedClaude(t, home, "2.1.358")
	syncTwice(t, home, "claude", "orchestration", "engram-memory")
	notify := must(hconfig.NotifyHooks(home))
	if got := commands(t, settings); !reflect.DeepEqual(got, map[string][]string{
		"PreToolUse":   {"local-hook", firstCommand(notify, "PreToolUse"), must(hconfig.BgGuardCommand(home))},
		"Notification": {firstCommand(notify, "Notification")},
		"SessionStart": {engram, "local-hook", must(hconfig.RewakeCommand(home))}, "PostCompact": {engram},
		"PostToolUse": {must(hconfig.RewakeAfterLaneCommand(home))}, "Stop": {must(hconfig.RewakeCommand(home))}}) {
		t.Errorf("claude %v", got)
	}
	if got := commands(t, codex); !reflect.DeepEqual(got, map[string][]string{
		"PreToolUse": {"local-hook", must(hconfig.LaneGuardCommand(home, "codex"))},
		"SessionStart": {firstCommand(must(hconfig.LaneSessionHooks(home)), "SessionStart"),
			must(engramcfg.HookCommand(home, "codex"))}}) {
		t.Errorf("codex %v", got)
	}
	for _, path := range []string{settings, codex} {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), `"${DOTFILES_LANE:-}"`) || strings.Contains(string(data), "${DOTFILES_LANE:+L}") {
			t.Errorf("%s kept the former lane marker", path)
		}
	}
}

// The notifier groups a sync before the lane guard failed closed wrote (the notifier on a bare python3:
// preFailClosed) are the newest earlier form, replaced by sync, never doubled, beside local groups; a second sync
// changes nothing. The guard's form of that sync (a missing guard exits 0) is still a managed invocation under the
// rule, though no sync drops the retired guard's group any more (stage 8c).
func TestAHomeSyncedBeforeTheGuardFailedClosedEndsWithOneManagedGroupPerEvent(t *testing.T) {
	h := newHygiene(t)
	home := h.home
	old := map[string]*py.Object{
		"claude_guard":      group(preFailClosed(preMoveGuard, home, "claude"), 15, "^Bash$"),
		"codex_guard":       group(preFailClosed(preMoveGuard, home, "codex"), 15, "^Bash$", "onFailure", "block"),
		"claude_ask":        group(preFailClosed(preRenameNotify, home, "claude"), 10, "^AskUserQuestion$"),
		"claude_permission": group(preFailClosed(preRenameNotify, home, "claude"), 10, "permission_prompt"),
	}
	if want := "[ -f '" + home + "/.local/lib/mux/lane_authority.py' ] || exit 0;"; !strings.Contains(
		firstCommand(py.NewObject("g", old["claude_guard"]), "g"), want) {
		t.Errorf("the guard form lost %q", want)
	}
	for name, script := range map[string]string{"claude_guard": hconfig.LaneGuardFixture,
		"codex_guard": hconfig.LaneGuardFixture, "claude_ask": hconfig.Notifier, "claude_permission": hconfig.Notifier} {
		if !dropped(home, old[name], script) {
			t.Errorf("%s is not dropped", name)
		}
	}
	settings, codex := filepath.Join(home, ".claude/settings.json"), filepath.Join(home, ".codex/hooks.json")
	writeJSON(t, settings, py.NewObject("hooks", py.NewObject(
		"PreToolUse", []any{bashLocal(), old["claude_ask"]}, "Notification", []any{old["claude_permission"]})))
	writeJSON(t, codex, py.NewObject("hooks", py.NewObject("PreToolUse", []any{localGroup})))
	syncTwice(t, home, "claude", "orchestration")
	notify := must(hconfig.NotifyHooks(home))
	got := commands(t, settings)
	if want := []string{"local-hook", firstCommand(notify, "PreToolUse"), must(hconfig.BgGuardCommand(home))}; !reflect.DeepEqual(got["PreToolUse"], want) {
		t.Errorf("PreToolUse %v", got["PreToolUse"])
	}
	if want := []string{firstCommand(notify, "Notification")}; !reflect.DeepEqual(got["Notification"], want) {
		t.Errorf("Notification %v", got["Notification"])
	}
	if got := commands(t, codex)["PreToolUse"]; !reflect.DeepEqual(got, []string{"local-hook",
		must(hconfig.LaneGuardCommand(home, "codex"))}) {
		t.Errorf("codex PreToolUse %v", got)
	}
}

// duringRename is the SHA-256 of each hook command a sync during the lane's rename wrote (main d94198f, either lane
// name), for a home at /HOME: frozen literals, never derived, so the dual-lane fixture cannot drift from what every
// machine synced before this change has installed.
var duringRename = map[[2]string]string{
	{"guard", "claude"}:  "2939d36576fc64382aa81b81ff214a1dbf49f3e1b9767a762d490b244b4256a6",
	{"guard", "codex"}:   "8f99dedadf0677869c932a0826dbec5fb35534f7922b9d3f5b9fd017df515190",
	{"guard", "agy"}:     "5476c40859a8c312abc974464e85d41bd068efb55134d97e2d61255b5a4a0f3f",
	{"notify", "claude"}: "0f278e210b3b16a45e6c62626b6509efe7badcf68c8357affeec021aa3dcec18",
	{"notify", "codex"}:  "281b92401338ae25ee2453b0877b2651112effeefa2297f7daf69eeb9b4b4b0d",
	{"notify", "agy"}:    "a4ba6e2e2d56962c7d01b7d37f932052b241faf7fe9d0d9699816e3e131188f7",
	{"session", "codex"}: "c0b72c696315f96d5d9f4b33cd0fc461600cc09c1a73ea209398019db2ef4c92",
	{"session", "agy"}:   "d31652e545ecc6fd6399893f47c5c5e3d9dd12ac79c83adb5391a7f68af562b1",
}

// A sync replaces the notifier's hooks of the sync before the owner-facing lanes' gate (#490), never doubling them.
func TestAHomeSyncedBeforeTheOwnerFacingGateGetsTheNewNotifyHooks(t *testing.T) {
	notifyHooksReplaced(t, func(command string) string {
		return hconfig.PreOwnerFacingFixture(hconfig.PreAdvisorNotifyFixture(command))
	})
}

// A sync replaces the notifier's hooks of the sync before the advisor lanes' gate (#545), never doubling them.
func TestAHomeSyncedBeforeTheAdvisorGateGetsTheNewNotifyHooks(t *testing.T) {
	notifyHooksReplaced(t, hconfig.PreAdvisorNotifyFixture)
}

// notifyHooksReplaced is a sync of a home holding the notifier's hooks in an earlier form: the current ones, once.
func notifyHooksReplaced(t *testing.T, form func(string) string) {
	t.Helper()
	h := newHygiene(t)
	notify := must(hconfig.NotifyHooks(h.home))
	old := py.NewObject()
	for _, event := range notify.Keys() {
		group := inForm(notify.Value(event), form)
		if firstCommand(py.NewObject("g", group), "g") == firstCommand(notify, event) {
			t.Fatalf("%s: the earlier form is the current one", event)
		}
		old.Set(event, []any{group})
	}
	settings := filepath.Join(h.home, ".claude/settings.json")
	writeJSON(t, settings, py.NewObject("hooks", old))
	syncTwice(t, h.home, "claude", "orchestration")
	got := commands(t, settings)
	if want := []string{firstCommand(notify, "PreToolUse"), must(hconfig.BgGuardCommand(h.home))}; !reflect.DeepEqual(got["PreToolUse"], want) {
		t.Errorf("PreToolUse %v", got["PreToolUse"])
	}
	if want := []string{firstCommand(notify, "Notification")}; !reflect.DeepEqual(got["Notification"], want) {
		t.Errorf("Notification %v", got["Notification"])
	}
}

// The lane session and root notifier groups a sync during the rename wrote (either lane name: the form every machine
// has before this change) are the newest earlier form, replaced by the current ones (LOOMATIC_LANE alone), never
// doubled, beside local groups; a second sync changes nothing. The dual form is pinned byte for byte to what that
// sync wrote (the retired guard's too, a fixture of the rule's tests).
func TestAHomeSyncedDuringTheLaneRenameEndsWithOneManagedGroupPerEvent(t *testing.T) {
	makers := map[string]func(home, kind string) string{
		"guard": hconfig.LaneGuardCommandFixture,
		// The notifier and the lane session hook as they were then: before the loomux switchover (#310).
		"notify":  hconfig.PreLoomuxNotifyCommandFixture,
		"session": hconfig.PreLoomuxLaneSessionCommandFixture,
	}
	for key, digest := range duringRename {
		t.Run(key[0]+"/"+key[1], func(t *testing.T) {
			current := makers[key[0]]("/HOME", key[1])
			written := hconfig.DualLaneCommandFixture(current)
			sum := sha256.Sum256([]byte(written))
			if hex.EncodeToString(sum[:]) != digest {
				t.Errorf("digest %x", sum)
			}
			if !strings.Contains(written, hconfig.DualLaneSetFixture) || strings.Contains(current, "DOTFILES_LANE") {
				t.Errorf("forms %q / %q", written, current)
			}
		})
	}
	h := newHygiene(t)
	home := h.home
	notify := must(hconfig.NotifyHooks(home))
	beforeLoomux := hconfig.BeforeLoomuxFixture(home)
	during := func(command string) string { return hconfig.DualLaneCommandFixture(beforeLoomux(command)) }
	old := map[string]*py.Object{
		"claude_guard":  inForm(hconfig.LaneGuardHooksFixture(home, "claude").Value("PreToolUse"), hconfig.DualLaneCommandFixture),
		"codex_guard":   inForm(hconfig.LaneGuardHooksFixture(home, "codex").Value("PreToolUse"), hconfig.DualLaneCommandFixture),
		"codex_session": inForm(must(hconfig.LaneSessionHooks(home)).Value("SessionStart"), during),
	}
	for _, event := range notify.Keys() {
		old["claude_"+event] = inForm(notify.Value(event), during)
	}
	for name, value := range old {
		if !strings.Contains(firstCommand(py.NewObject("g", value), "g"), hconfig.DualLaneSetFixture) {
			t.Errorf("%s is not in the dual form", name)
		}
	}
	settings, codex := filepath.Join(home, ".claude/settings.json"), filepath.Join(home, ".codex/hooks.json")
	writeJSON(t, settings, py.NewObject("hooks", py.NewObject(
		"PreToolUse", []any{bashLocal(), old["claude_PreToolUse"]}, "Notification", []any{old["claude_Notification"]})))
	writeJSON(t, codex, py.NewObject("hooks", py.NewObject("PreToolUse", []any{localGroup},
		"SessionStart", []any{old["codex_session"]})))
	syncTwice(t, home, "claude", "orchestration")
	got := commands(t, settings)
	if want := []string{"local-hook", firstCommand(notify, "PreToolUse"), must(hconfig.BgGuardCommand(home))}; !reflect.DeepEqual(got["PreToolUse"], want) {
		t.Errorf("PreToolUse %v", got["PreToolUse"])
	}
	if want := []string{firstCommand(notify, "Notification")}; !reflect.DeepEqual(got["Notification"], want) {
		t.Errorf("Notification %v", got["Notification"])
	}
	codexGot := commands(t, codex)
	if !reflect.DeepEqual(codexGot["PreToolUse"], []string{"local-hook", must(hconfig.LaneGuardCommand(home, "codex"))}) {
		t.Errorf("codex PreToolUse %v", codexGot["PreToolUse"])
	}
	if want := []string{firstCommand(must(hconfig.LaneSessionHooks(home)), "SessionStart")}; !reflect.DeepEqual(codexGot["SessionStart"], want) {
		t.Errorf("codex SessionStart %v", codexGot["SessionStart"])
	}
	for _, path := range []string{settings, codex} {
		if data, _ := os.ReadFile(path); strings.Contains(string(data), "DOTFILES_LANE") {
			t.Errorf("%s kept DOTFILES_LANE", path)
		}
	}
}
