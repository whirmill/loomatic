package autoname

// test_herdr_autoname.py: the plugin names unnamed agent panes after their branch or session title; a fake herdr (this
// test binary in its child mode, FAKE_HERDR's port), real git.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const fakeMarker = "AUTONAME_FAKE_HERDR"

func TestMain(m *testing.M) {
	if os.Getenv(fakeMarker) == "1" {
		os.Exit(fakeHerdr(os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

type fakeState struct {
	Panes []map[string]any `json:"panes"`
	Tabs  []map[string]any `json:"tabs"`
}

// fakeHerdr is FAKE_HERDR: pane get/rename and tab list/rename over the JSON state in FAKE_STATE, each call logged
// to FAKE_LOG.
func fakeHerdr(args []string) int {
	path := os.Getenv("FAKE_STATE")
	data, err := os.ReadFile(path)
	if err != nil {
		return 1
	}
	var state fakeState
	if json.Unmarshal(data, &state) != nil {
		return 1
	}
	log, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return 1
	}
	log.WriteString(strings.Join(args, " ") + "\n")
	log.Close()
	find := func(items []map[string]any, key, id string) map[string]any {
		for _, item := range items {
			if item[key] == id {
				return item
			}
		}
		return nil
	}
	print := func(value any) {
		out, _ := json.Marshal(value)
		os.Stdout.Write(append(out, '\n'))
	}
	switch {
	case len(args) >= 3 && args[0] == "pane" && args[1] == "get":
		if pane := find(state.Panes, "pane_id", args[2]); pane != nil {
			print(map[string]any{"result": map[string]any{"pane": pane}})
		} else {
			os.Stdout.WriteString("\n")
		}
	case len(args) >= 4 && args[0] == "pane" && args[1] == "rename":
		find(state.Panes, "pane_id", args[2])["label"] = args[3]
		print(map[string]any{"result": map[string]any{}})
	case len(args) >= 2 && args[0] == "tab" && args[1] == "list":
		print(map[string]any{"result": map[string]any{"tabs": state.Tabs}})
	case len(args) >= 4 && args[0] == "tab" && args[1] == "rename":
		find(state.Tabs, "tab_id", args[2])["label"] = args[3]
		print(map[string]any{"result": map[string]any{}})
	}
	out, _ := json.Marshal(state)
	if os.WriteFile(path, out, 0o644) != nil {
		return 1
	}
	return 0
}

type fixture struct {
	t                                    *testing.T
	base, herdr, state, log, pluginState string
	repo, worktree                       string
	env                                  shared.Env
}

func newFixture(t *testing.T) *fixture {
	base := gokit.Home(t)
	f := &fixture{t: t, base: base, herdr: filepath.Join(base, "herdr"), state: filepath.Join(base, "state.json"),
		log: filepath.Join(base, "calls.log"), pluginState: filepath.Join(base, "plugin-state"),
		repo: filepath.Join(base, "repo"), worktree: filepath.Join(base, "wt")}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := "#!/bin/sh\n" + fakeMarker + "=1 exec " + shared.Quote(self) + " \"$@\"\n"
	if err := os.WriteFile(f.herdr, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	gitEnv := gokit.Env(t, "PATH="+gokit.SystemPath(), "GIT_CONFIG_GLOBAL="+filepath.Join(base, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1")
	for _, args := range [][]string{{"init", "-q", "-b", "main", f.repo},
		{"-C", f.repo, "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", f.repo, "worktree", "add", "-q", "-b", "feat/fast-lanes", f.worktree}} {
		command := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		command.Env = gitEnv
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	f.env = shared.Env{}
	for _, entry := range gitEnv {
		key, value, _ := strings.Cut(entry, "=")
		f.env[key] = value
	}
	return f
}

func (f *fixture) pane(fields map[string]any) map[string]any {
	pane := map[string]any{"pane_id": "w1:p2", "tab_id": "w1:t2", "agent": "claude", "label": nil, "cwd": f.repo,
		"terminal_title_stripped": "Revisione test di bootstrap"}
	for key, value := range fields {
		pane[key] = value
	}
	return pane
}

func (f *fixture) write(state fakeState) {
	data, _ := json.Marshal(state)
	if err := os.WriteFile(f.state, data, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) read() fakeState {
	var state fakeState
	data, err := os.ReadFile(f.state)
	if err != nil || json.Unmarshal(data, &state) != nil {
		f.t.Fatalf("fake state: %v", err)
	}
	return state
}

func (f *fixture) fire(pane map[string]any, tabLabel string) fakeState {
	f.t.Helper()
	if _, err := os.Stat(f.state); err != nil {
		f.write(fakeState{[]map[string]any{pane}, []map[string]any{{"tab_id": pane["tab_id"], "label": tabLabel}}})
	}
	event, _ := json.Marshal(map[string]any{"event": "pane_agent_status_changed",
		"data": map[string]any{"pane_id": pane["pane_id"], "agent_status": "idle"}})
	env := shared.Env{}
	for key, value := range f.env {
		env[key] = value
	}
	env["HERDR_BIN_PATH"], env["HERDR_PLUGIN_EVENT_JSON"] = f.herdr, string(event)
	env["HERDR_PLUGIN_STATE_DIR"], env["FAKE_STATE"], env["FAKE_LOG"] = f.pluginState, f.state, f.log
	var stderr strings.Builder
	if code := Main(Deps{Env: env, Stderr: &stderr}); code != 0 {
		f.t.Fatalf("exit %d: %s", code, stderr.String())
	}
	return f.read()
}

func label(state fakeState, kind string) any {
	if kind == "tab" {
		return state.Tabs[0]["label"]
	}
	return state.Panes[0]["label"]
}

// test_manifest_subscribes_one_event_and_runs_the_script (its command runs the loomux binary's entry, #310)
func TestManifestSubscribesOneEvent(t *testing.T) {
	var manifest struct {
		ID     string `toml:"id"`
		Events []struct {
			On      string   `toml:"on"`
			Command []string `toml:"command"`
		} `toml:"events"`
	}
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "tools/loomux/herdr-plugins/autoname/herdr-plugin.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "loomatic.autoname" || len(manifest.Events) != 1 || manifest.Events[0].On != "pane.agent_status_changed" {
		t.Fatalf("%+v", manifest)
	}
	// It runs the installed loomux binary's autoname entry, and nothing while loomux is not installed (#310).
	launcher := `b="$HOME/.local/bin/loomux"; [ -f "$b" ] && [ -x "$b" ] || exit 0; exec "$b" --as=` + Entry
	if got := manifest.Events[0].Command; len(got) != 3 || got[0] != "/bin/sh" || got[1] != "-c" || got[2] != launcher {
		t.Fatalf("command %q", got)
	}
}

// test_session_title_names_pane_and_numbered_tab
func TestSessionTitleNamesPaneAndNumberedTab(t *testing.T) {
	f := newFixture(t)
	state := f.fire(f.pane(nil), "3")
	if label(state, "pane") != "revisione-test-di-bootstrap" || label(state, "tab") != "revisione-test-di-bootstrap" {
		t.Fatalf("%+v", state)
	}
}

// test_a_task_branch_wins_over_the_title
func TestATaskBranchWinsOverTheTitle(t *testing.T) {
	f := newFixture(t)
	if got := label(f.fire(f.pane(map[string]any{"cwd": f.worktree}), "3"), "pane"); got != "feat-fast-lanes" {
		t.Fatalf("%v", got)
	}
}

// test_codex_suffix_long_titles_and_accents
func TestCodexSuffixLongTitlesAndAccents(t *testing.T) {
	f := newFixture(t)
	state := f.fire(f.pane(map[string]any{"agent": "codex",
		"terminal_title_stripped": "Aggiornamento cache sessioni e password policy | app"}), "3")
	if got, _ := label(state, "pane").(string); got != "aggiornamento-cache-sessioni" || len(got) > 32 {
		t.Fatalf("%q", got)
	}
	// Beyond the Python case (its title is cut at 32 characters before the suffix counts): a short one.
	os.Remove(f.state)
	os.RemoveAll(f.pluginState)
	state = f.fire(f.pane(map[string]any{"agent": "codex", "terminal_title_stripped": "Fix login | app"}), "3")
	if got := label(state, "pane"); got != "fix-login" {
		t.Fatalf("short title with Codex's suffix: %v", got)
	}
}

// test_names_set_by_others_are_kept
func TestNamesSetByOthersAreKept(t *testing.T) {
	f := newFixture(t)
	if got := label(f.fire(f.pane(map[string]any{"label": "my-own-name"}), "3"), "pane"); got != "my-own-name" {
		t.Fatalf("%v", got)
	}
	if log, _ := os.ReadFile(f.log); strings.Contains(string(log), "rename") {
		t.Fatalf("renamed: %s", log)
	}
}

// test_a_tab_someone_named_is_kept_but_the_pane_is_named
func TestATabSomeoneNamedIsKeptButThePaneIsNamed(t *testing.T) {
	f := newFixture(t)
	state := f.fire(f.pane(nil), "team-notes")
	if label(state, "pane") != "revisione-test-di-bootstrap" || label(state, "tab") != "team-notes" {
		t.Fatalf("%+v", state)
	}
}

// test_its_own_name_follows_a_new_title_then_stops_when_renamed
func TestItsOwnNameFollowsANewTitleThenStopsWhenRenamed(t *testing.T) {
	f := newFixture(t)
	f.fire(f.pane(nil), "3")
	state := f.read()
	state.Panes[0]["terminal_title_stripped"] = "Backup CNPG pre-deploy"
	f.write(state)
	if got := label(f.fire(f.pane(nil), "3"), "pane"); got != "backup-cnpg-pre-deploy" {
		t.Fatalf("%v", got)
	}
	state = f.read()
	state.Panes[0]["label"] = "user-choice"
	f.write(state)
	if got := label(f.fire(f.pane(nil), "3"), "pane"); got != "user-choice" {
		t.Fatalf("%v", got)
	}
}

// test_generic_titles_shells_and_failures_do_nothing (Antigravity's own titles are generic too, #141)
func TestGenericTitlesShellsAndFailuresDoNothing(t *testing.T) {
	f := newFixture(t)
	for _, fields := range []map[string]any{{"terminal_title_stripped": "repo"},
		{"terminal_title_stripped": "Claude Code"}, {"agent": nil}, {"terminal_title_stripped": ""},
		{"agent": "agy", "terminal_title_stripped": "agy"}, {"agent": "agy", "terminal_title_stripped": "Antigravity"},
		{"agent": "agy", "terminal_title_stripped": "antigravity-cli"}} {
		os.Remove(f.state)
		if got := label(f.fire(f.pane(fields), "3"), "pane"); got != nil {
			t.Errorf("%v: named %v", fields, got)
		}
	}
	f.write(fakeState{[]map[string]any{}, []map[string]any{}})
	f.fire(f.pane(nil), "3") // unknown pane: silent
}

// The slug's own cases beyond the suite: accents fold (NFKD), a dangling short word is cut, a name must start with
// a letter, and a malformed event exits 1 as the Python's uncaught error does.
func TestSlugFoldsAccentsAndCutsDanglingWords(t *testing.T) {
	for text, want := range map[string]string{
		"Révision café ﬁnale":                     "revision-cafe-finale",
		"Straße":                                  "strae",
		"Ａｕｔｏ ｎａｍｅ":                               "auto-name",
		"aggiornamento cache sessioni e password": "aggiornamento-cache-sessioni",
		"123 go": "",
		"":       "",
	} {
		if got := slug(text); got != want {
			t.Errorf("slug(%q) = %q, want %q", text, got, want)
		}
	}
	var stderr strings.Builder
	if code := Main(Deps{Env: shared.Env{"HERDR_PLUGIN_EVENT_JSON": "[]", "HERDR_PLUGIN_STATE_DIR": "/nonexistent"},
		Stderr: &stderr}); code != 1 || !slices.Contains([]string{"herdr-autoname: AttributeError\n"}, stderr.String()) {
		t.Fatalf("malformed event: %d %q", code, stderr.String())
	}
	if code := Main(Deps{Env: shared.Env{"HERDR_PLUGIN_EVENT_JSON": "{not json"}}); code != 0 {
		t.Fatalf("bad JSON: %d", code)
	}
}
