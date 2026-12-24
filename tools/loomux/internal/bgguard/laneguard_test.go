package bgguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// formCommands are one command per destructive git form (#478), with the form it runs.
var formCommands = []struct{ form, command string }{
	{shared.GitResetHard, "git reset --hard HEAD~1"},
	{shared.GitDiscard, "git checkout -- tools/x.go"},
	{shared.GitDiscard, "git restore tools/x.go"},
	{shared.GitClean, "git clean -fd"},
	{shared.GitStashDrop, "git stash drop"},
	{shared.GitBranchDelete, "git branch -D feat/old"},
	{shared.GitForcePush, "git push --force origin feat/x"},
	{shared.GitForcePush, "git push --force-with-lease origin feat/x"},
}

func TestLaneFormsFindsEachDestructiveGitForm(t *testing.T) {
	for command, want := range map[string]string{
		// reset --hard
		"git reset --hard":                        shared.GitResetHard,
		"git -C /work reset --hard origin/main":   shared.GitResetHard,
		"git -c core.x=1 --no-pager reset --hard": shared.GitResetHard,
		"git reset --ha":                          shared.GitResetHard, // git's unique prefix
		"/usr/bin/git reset --hard":               shared.GitResetHard,
		"g''it reset --hard":                      shared.GitResetHard,
		"\\git reset --hard":                      shared.GitResetHard,
		// checkout / restore / switch over the worktree
		"git checkout -- .":                   shared.GitDiscard,
		"git checkout HEAD -- a.go":           shared.GitDiscard,
		"git checkout .":                      shared.GitDiscard,
		"git checkout -f main":                shared.GitDiscard,
		"git checkout --force main":           shared.GitDiscard,
		"git restore .":                       shared.GitDiscard,
		"git restore --worktree a.go":         shared.GitDiscard,
		"git restore -SW a.go":                shared.GitDiscard,
		"git restore --source=HEAD~1 a.go":    shared.GitDiscard,
		"git switch -f main":                  shared.GitDiscard,
		"git switch --discard-changes main":   shared.GitDiscard,
		"git checkout --pathspec-from-file=f": shared.GitDiscard,
		// clean
		"git clean -f":           shared.GitClean,
		"git clean -xdf":         shared.GitClean,
		"git clean --force -d":   shared.GitClean,
		"git clean -e '*.go' -f": shared.GitClean,
		// stash
		"git stash drop stash@{1}": shared.GitStashDrop,
		"git stash clear":          shared.GitStashDrop,
		// branch
		"git branch -D x":               shared.GitBranchDelete,
		"git branch --delete --force x": shared.GitBranchDelete,
		"git branch -d -f x":            shared.GitBranchDelete,
		"git branch -df x":              shared.GitBranchDelete,
		// push
		"git push -f":           shared.GitForcePush,
		"git push -fu origin x": shared.GitForcePush,
		"git push --force-with-lease=x:abc origin x": shared.GitForcePush,
		"git push origin +feat/x":                    shared.GitForcePush,
		"git push --mirror backup":                   shared.GitForcePush,
		"git push --for origin x":                    shared.GitForcePush,
		// wrappers, chaining and nesting
		"cd /work && git reset --hard":           shared.GitResetHard,
		"make; git reset --hard":                 shared.GitResetHard,
		"FOO=1 env -i git reset --hard":          shared.GitResetHard,
		"command git reset --hard":               shared.GitResetHard,
		"timeout 30 git push -f":                 shared.GitForcePush,
		"lane-heavy git clean -fdx":              shared.GitClean,
		"loomux-job run p -- git push --force":   shared.GitForcePush,
		"bash -lc 'git reset --hard'":            shared.GitResetHard,
		"sh -c \"cd x && git stash drop\"":       shared.GitStashDrop,
		"echo $(git reset --hard)":               shared.GitResetHard,
		"echo `git branch -D x`":                 shared.GitBranchDelete,
		"(git clean -f)":                         shared.GitClean,
		"{ git clean -f; }":                      shared.GitClean,
		"if true; then git reset --hard; fi":     shared.GitResetHard,
		"eval git reset --hard":                  shared.GitResetHard,
		"eval 'git push -f'":                     shared.GitForcePush,
		"git status | head -3\ngit reset --hard": shared.GitResetHard,
	} {
		forms, background, deep := LaneForms(command)
		if !slices.Equal(forms, []string{want}) || background || deep {
			t.Errorf("LaneForms(%q) = %v %v %v, want [%s]", command, forms, background, deep, want)
		}
	}
}

func TestLaneFormsLeavesEveryOtherGitAlone(t *testing.T) {
	for _, command := range []string{
		"git status", "git reset", "git reset --soft HEAD~1", "git reset --mixed a.go", "git reset --keep x",
		"git checkout main", "git checkout -b feat/x", "git checkout -", "git checkout -B x origin/x",
		"git restore --staged a.go", "git restore -S a.go", "git switch main", "git switch -c feat/x",
		"git clean -n", "git clean -fn", "git clean --dry-run -f", "git stash", "git stash pop", "git stash list",
		"git stash push -m x", "git branch -d x", "git branch -m a b", "git branch --list",
		"git push", "git push -u origin feat/x", "git push origin HEAD:feat/x", "git push --force-if-includes",
		"git push --follow-tags", "git commit -m 'git reset --hard'", `git commit -m "git push --force"`,
		"git log --grep='reset --hard'", "git reset --help", "git push -h",
		"echo git reset --hard", "echo 'git reset --hard && git push -f'", "grep -n 'git clean -f' x",
		"gh pr create --body-file b.md", "rg 'branch -D'",
		"cat > b.md <<'EOF'\ngit reset --hard\ngit push --force\nEOF\ngh pr create --body-file b.md",
		"cat <<-EOF\n\tgit stash drop\n\tEOF",
		"git config alias.x 'reset --hard'",
		"mygit reset --hard", "git-reset --hard",
	} {
		forms, background, deep := LaneForms(command)
		if len(forms) > 0 || background || deep {
			t.Errorf("LaneForms(%q) = %v %v %v, want nothing", command, forms, background, deep)
		}
	}
}

func TestLaneFormsTellsABackgroundingAmpersandFromTheOtherAmpersands(t *testing.T) {
	for command, want := range map[string]bool{
		"sleep 10 &":             true,
		"npm run dev & npm test": true,
		"make &\nwait":           true,
		"(make &)":               true,
		"nohup ./server &":       true,
		"bash -c 'make &'":       true,
		"echo $(make &)":         true,
		"curl http://x/?a=1&b=2": true,
		"make && make test":      false,
		"make || true":           false,
		"make 2>&1 | tail -5":    false,
		"make >/dev/null 2>&1":   false,
		"make &>/tmp/log":        false,
		"make &>>/tmp/log":       false,
		"make |& tee log":        false,
		"exec 3>&-":              false,
		"echo 'a & b'":           false,
		`echo "a & b"`:           false,
		`echo a\&b`:              false,
		"echo $((3 & 1))":        false,
		"((x = 3 & 1))":          false,
		"case $x in a) echo a;& b) echo b;; esac": false,
		"cat <<EOF\nsleep 1 &\nEOF":               false,
		"make # not & here":                       false,
	} {
		_, background, _ := LaneForms(command)
		if background != want {
			t.Errorf("LaneForms(%q) background = %v, want %v", command, background, want)
		}
	}
}

// laneHome is a lane state directory with one lane's start record (record nil: no record).
func laneHome(t *testing.T, lane string, record map[string]any) shared.Env {
	t.Helper()
	state := t.TempDir()
	if record != nil {
		path := filepath.Join(state, "lane", lane, ".meta", "lane.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(record)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return shared.Env{"XDG_STATE_HOME": state, "HOME": t.TempDir(), "REX_BLOCK": "block:lane",
		"LOOMATIC_LANE": lane, "LOOMATIC_LANE_GENERATION": "g1"}
}

// harnessPayload is the hook payload each adapter reads for a shell command.
func harnessPayload(harness, command string) string {
	var value any
	switch harness {
	case HarnessClaude:
		value = map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{
			"command": command}}
	case HarnessCodex:
		value = map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{
			"command": command}, "cwd": "/work"}
	case HarnessAgy:
		value = map[string]any{"toolCall": map[string]any{"id": "1", "name": "run_command", "args": map[string]any{
			"CommandLine": command}}, "cwd": "/work"}
	case HarnessPi:
		value = map[string]any{"command": command, "cwd": "/work"}
	}
	data, _ := json.Marshal(value)
	return string(data)
}

// verdict runs the hook as one harness and reads its answer: the deny reason, "" for an allow; ok false for an answer
// that is not the harness's own.
func verdict(t *testing.T, harness string, env shared.Env, input string) (string, bool) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := Main([]string{harness}, Deps{Stdin: strings.NewReader(input), Stdout: &stdout, Stderr: &stderr, Env: env})
	out := stdout.String()
	if code != 0 || strings.Count(out, "\n") > 1 {
		return "", false
	}
	switch harness {
	case HarnessAgy:
		var answer struct{ Decision, Reason string }
		if json.Unmarshal([]byte(out), &answer) != nil {
			return "", false
		}
		if answer.Decision == "ask" {
			return "", true
		}
		return answer.Reason, answer.Decision == "deny" && answer.Reason != ""
	case HarnessPi:
		var answer struct {
			Block  *bool
			Reason string
		}
		if json.Unmarshal([]byte(out), &answer) != nil || answer.Block == nil {
			return "", false
		}
		return answer.Reason, *answer.Block == (answer.Reason != "")
	}
	if out == "" {
		return "", true
	}
	var answer struct {
		Specific struct {
			Event    string `json:"hookEventName"`
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal([]byte(out), &answer) != nil || answer.Specific.Event != "PreToolUse" ||
		answer.Specific.Decision != "deny" {
		return "", false
	}
	return answer.Specific.Reason, answer.Specific.Reason != ""
}

var harnesses = []string{HarnessClaude, HarnessCodex, HarnessAgy, HarnessPi}

func TestEachHarnessRefusesEachUngrantedFormInALane(t *testing.T) {
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{}})
	for _, harness := range harnesses {
		for _, item := range formCommands {
			reason, ok := verdict(t, harness, env, harnessPayload(harness, item.command))
			// The refusal sends the lane to its coordinator, never to `lane brief` (#478 review B1).
			if !ok || !strings.Contains(reason, "needed: "+item.form) || !strings.Contains(reason, "Lane lane-a") ||
				!strings.Contains(reason, "ask your coordinator for the grant") || strings.Contains(reason, "lane brief") {
				t.Errorf("%s %q: %v %q", harness, item.command, ok, reason)
			}
		}
	}
}

func TestEachHarnessAllowsAGrantedForm(t *testing.T) {
	for _, item := range formCommands {
		env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{item.form}})
		for _, harness := range harnesses {
			if reason, ok := verdict(t, harness, env, harnessPayload(harness, item.command)); !ok || reason != "" {
				t.Errorf("%s %q granted %s: %v %q", harness, item.command, item.form, ok, reason)
			}
		}
	}
	// A grant covers its own form only: both forms of one line need both.
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{shared.GitResetHard}})
	reason, _ := verdict(t, HarnessClaude, env, harnessPayload(HarnessClaude, "git reset --hard && git clean -f"))
	if !strings.Contains(reason, "needed: clean") || strings.Contains(reason, "needed: reset-hard") {
		t.Errorf("partial grant: %q", reason)
	}
}

func TestEachHarnessRefusesABackgroundingAmpersandInALaneWhateverItsGrant(t *testing.T) {
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{"reset-hard"}})
	for _, harness := range harnesses {
		reason, ok := verdict(t, harness, env, harnessPayload(harness, "npm run dev &"))
		if !ok || reason != LaneBackgroundReason {
			t.Errorf("%s: %v %q", harness, ok, reason)
		}
		if reason, ok := verdict(t, harness, env, harnessPayload(harness, "make && make test 2>&1")); !ok || reason != "" {
			t.Errorf("%s &&: %v %q", harness, ok, reason)
		}
	}
}

func TestTheLaneCheckFailsClosedWithoutAReadableGrant(t *testing.T) {
	for _, item := range []struct {
		name, lane string
		record     map[string]any
		env        map[string]string
		problem    string
	}{
		{"no record", "lane-a", nil, nil, "no readable lane record"},
		{"no grant key", "lane-a", map[string]any{"generation": "g1"}, nil, "its record has no grant"},
		{"grant not a list", "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: "reset-hard"}, nil,
			"malformed"},
		{"grant item not a string", "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{1}}, nil,
			"malformed"},
		{"another generation", "lane-a", map[string]any{"generation": "g0", shared.GitGrantKey: []any{"reset-hard"}},
			nil, "not this lane's generation"},
		// #478 review S5: the generation binds both ways.
		{"a record without a generation", "lane-a", map[string]any{shared.GitGrantKey: []any{"reset-hard"}}, nil,
			"not this lane's generation"},
		{"a record with a null generation", "lane-a", map[string]any{"generation": nil,
			shared.GitGrantKey: []any{"reset-hard"}}, nil, "not this lane's generation"},
		{"a record with a number generation", "lane-a", map[string]any{"generation": 1,
			shared.GitGrantKey: []any{"reset-hard"}}, nil, "not this lane's generation"},
		{"an environment without a generation", "lane-a", map[string]any{"generation": "g1",
			shared.GitGrantKey: []any{"reset-hard"}}, map[string]string{"LOOMATIC_LANE_GENERATION": ""},
			"not this lane's generation"},
		{"no lane name", "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{"reset-hard"}},
			map[string]string{"LOOMATIC_LANE": ""}, "no lane name"},
		{"a pre-rename lane", "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{"reset-hard"}},
			map[string]string{"LOOMATIC_LANE": "", "LOOMATIC_LANE_GENERATION": "", "DOTFILES_LANE": "lane-a"},
			"no lane name"},
	} {
		env := laneHome(t, item.lane, item.record)
		for key, value := range item.env {
			env[key] = value
		}
		for _, harness := range harnesses {
			reason, ok := verdict(t, harness, env, harnessPayload(harness, "git reset --hard"))
			if !ok || !strings.Contains(reason, item.problem) || !strings.Contains(reason, "needed: reset-hard") {
				t.Errorf("%s, %s: %v %q", item.name, harness, ok, reason)
			}
		}
	}
}

func TestTheLaneCheckRefusesWhatItCannotRead(t *testing.T) {
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{}})
	for _, harness := range harnesses {
		for name, input := range map[string]string{"malformed": "{not json", "empty": "", "array": "[1]"} {
			reason, ok := verdict(t, harness, env, input)
			if !ok || !strings.HasPrefix(reason, laneUnread) {
				t.Errorf("%s %s: %v %q", harness, name, ok, reason)
			}
		}
		deep := strings.Repeat("$(", maxDepth+2) + "ls" + strings.Repeat(")", maxDepth+2)
		if reason, ok := verdict(t, harness, env, harnessPayload(harness, deep)); !ok || !strings.Contains(reason,
			"nests too deeply") {
			t.Errorf("%s deep: %v %q", harness, ok, reason)
		}
	}
	// An internal error refuses too.
	var stdout, stderr strings.Builder
	Main([]string{HarnessCodex}, Deps{Stdin: panicking{}, Stdout: &stdout, Stderr: &stderr, Env: env})
	if !strings.Contains(stdout.String(), `"permissionDecision":"deny"`) {
		t.Errorf("panic in a lane: %q %q", stdout.String(), stderr.String())
	}
	// A tool that runs no shell command is no lane matter.
	for harness, input := range map[string]string{
		HarnessClaude: `{"tool_name":"Read","tool_input":{"file_path":"x"}}`,
		HarnessCodex:  `{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n git reset --hard"}}`,
		HarnessAgy:    `{"toolCall":{"name":"view_file","args":{"AbsolutePath":"/x"}}}`,
	} {
		if reason, ok := verdict(t, harness, env, input); !ok || reason != "" {
			t.Errorf("%s other tool: %v %q", harness, ok, reason)
		}
	}
	// A Codex argument vector is read as the words it runs.
	argv := `{"tool_name":"shell","tool_input":{"command":["bash","-lc","git push -f"]}}`
	if reason, _ := verdict(t, HarnessCodex, env, argv); !strings.Contains(reason, "needed: force-push") {
		t.Errorf("codex argv: %q", reason)
	}
}

func TestTheRootIsNeverJudgedByTheLaneCheck(t *testing.T) {
	root := shared.Env{"REX_BLOCK": "block:root", "HOME": t.TempDir(), "XDG_STATE_HOME": t.TempDir()}
	for _, harness := range harnesses {
		for _, command := range []string{"git reset --hard", "git push --force", "npm run dev &", "git clean -fdx"} {
			if reason, ok := verdict(t, harness, root, harnessPayload(harness, command)); !ok || reason != "" {
				t.Errorf("root %s %q: %v %q", harness, command, ok, reason)
			}
		}
	}
	// The root keeps its own checks exactly: a background launch and a headless run are still denied for claude only,
	// a malformed payload is still allowed with its diagnostic.
	if reason, _ := verdict(t, HarnessClaude, root, payload("make", true)); reason != Reason {
		t.Errorf("root background launch: %q", reason)
	}
	if reason, _ := verdict(t, HarnessCodex, root, payload("make", true)); reason != "" {
		t.Errorf("root codex background flag: %q", reason)
	}
	_, stdout, stderr := hook(t, root, "{not json")
	if stdout != "" || !strings.Contains(stderr, "call allowed") {
		t.Errorf("root malformed: %q %q", stdout, stderr)
	}
	// The user's switch turns the lane check off too.
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{}})
	env[Switch] = "0"
	for _, harness := range harnesses {
		if reason, ok := verdict(t, harness, env, harnessPayload(harness, "git reset --hard")); !ok || reason != "" {
			t.Errorf("switched off %s: %v %q", harness, ok, reason)
		}
	}
}

func TestALaneKeepsTheRootChecks(t *testing.T) {
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{}})
	if reason, _ := verdict(t, HarnessClaude, env, payload("make", true)); reason != Reason {
		t.Errorf("lane background launch: %q", reason)
	}
	if reason, _ := verdict(t, HarnessClaude, env, payload("codex exec hi", false)); reason != HeadlessReason {
		t.Errorf("lane headless: %q", reason)
	}
	if reason, _ := verdict(t, HarnessClaude, env, payload("lane wait x", true)); reason != "" {
		t.Errorf("lane wait: %q", reason)
	}
}

func TestAnUnknownHarnessIsAllowedWithADiagnostic(t *testing.T) {
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{}})
	var stdout, stderr strings.Builder
	code := Main([]string{"emacs"}, Deps{Stdin: strings.NewReader(harnessPayload(HarnessClaude, "git reset --hard")),
		Stdout: &stdout, Stderr: &stderr, Env: env})
	if code != 0 || stdout.String() != "" || !strings.Contains(stderr.String(), "unknown harness") {
		t.Errorf("%d %q %q", code, stdout.String(), stderr.String())
	}
}

// #478 review S1, S2, S4 and nits: line continuations, clustered shell options, checkout's tree-ish and whole-tree
// forms, eval --, xargs, --attr-source.
func TestLaneFormsReadsTheReviewedForms(t *testing.T) {
	for command, want := range map[string]string{
		"git -C /some/long/worktree \\\n  reset --hard":         shared.GitResetHard,
		"git \\\n  push --force origin feat/x":                  shared.GitForcePush,
		"git stash \\\n  drop":                                  shared.GitStashDrop,
		"\\\n  git reset --hard":                                shared.GitResetHard,
		"git clean \\\n\t-fd":                                   shared.GitClean,
		"bash -euo pipefail -c 'git reset --hard HEAD~1'":       shared.GitResetHard,
		"bash -eo pipefail -c 'git clean -f'":                   shared.GitClean,
		"bash -euoc pipefail 'git stash drop'":                  shared.GitStashDrop,
		"bash -o pipefail -O extglob -c 'git push -f'":          shared.GitForcePush,
		"git checkout HEAD tools/x.go":                          shared.GitDiscard,
		"git checkout HEAD~1 a.go b.go":                         shared.GitDiscard,
		"git checkout ./":                                       shared.GitDiscard,
		"git checkout :/":                                       shared.GitDiscard,
		"git checkout --ours a.go":                              shared.GitDiscard,
		"git checkout --theirs a.go":                            shared.GitDiscard,
		"git checkout -2 a.go":                                  shared.GitDiscard,
		"git checkout -3 a.go":                                  shared.GitDiscard,
		"eval -- 'git reset --hard'":                            shared.GitResetHard,
		"git branch | grep feat/ | xargs git branch -D":         shared.GitBranchDelete,
		"git diff --name-only | xargs -I {} git checkout -- {}": shared.GitDiscard,
		"xargs -n1 -P 4 git clean -f":                           shared.GitClean,
		// round 2 nit 1: GNU's optional-value flags take no separate word
		"git diff --name-only | xargs -i git checkout -- {}": shared.GitDiscard,
		"git branch | xargs -l git branch -D":                shared.GitBranchDelete,
		"xargs -e git reset --hard":                          shared.GitResetHard,
		"xargs --replace git clean -f":                       shared.GitClean,
		"xargs -i{} git checkout -- {}":                      shared.GitDiscard,
		"xargs --max-lines git push -f":                      shared.GitForcePush,
		"git --attr-source HEAD reset --hard":                shared.GitResetHard,
	} {
		forms, background, deep := LaneForms(command)
		if !slices.Equal(forms, []string{want}) || background || deep {
			t.Errorf("LaneForms(%q) = %v %v %v, want [%s]", command, forms, background, deep, want)
		}
	}
	for _, command := range []string{
		"git checkout -b feat/x origin/main", "git checkout -B feat/x origin/feat/x", "git checkout --orphan gh-pages",
		"git checkout -b feat/x", "git checkout main", "git checkout --track origin/feat/x",
		"git status \\\n  --short", "bash -euo pipefail -c 'git status'", "xargs git log",
		"(( x = 1 << 2 ))\ngit status", "(( x = 1 << 2 ))\necho done",
	} {
		forms, background, deep := LaneForms(command)
		if len(forms) > 0 || background || deep {
			t.Errorf("LaneForms(%q) = %v %v %v, want nothing", command, forms, background, deep)
		}
	}
	// A shift in ((...)) is no here-document: the lines after it are still read.
	if forms, _, _ := LaneForms("(( x = 1 << 2 ))\ngit reset --hard"); !slices.Equal(forms, []string{shared.GitResetHard}) {
		t.Errorf("after a shift: %v", forms)
	}
}

// The headless check, a root's, keeps its reading of continuations and clustered options (#478: no root change).
func TestTheRootsHeadlessReadingIsUnchanged(t *testing.T) {
	for command, want := range map[string]string{
		"codex exec hi":                         "codex exec",
		"bash -c 'codex exec hi'":               "codex exec",
		"bash -euo pipefail -c 'codex exec hi'": "",
		"\\\n  codex exec hi":                   "",
	} {
		if got := Headless(command); got != want {
			t.Errorf("Headless(%q) = %q, want %q", command, got, want)
		}
	}
}

// #478 review S6 and nit 9: Codex's shell tools by every name and key, null fields fail closed in a lane.
func TestCodexShellCommandsAreReadByEveryNameAndKey(t *testing.T) {
	env := laneHome(t, "lane-a", map[string]any{"generation": "g1", shared.GitGrantKey: []any{}})
	for name, input := range map[string]string{
		"shell_command, command":   `{"tool_name":"shell_command","tool_input":{"command":"git reset --hard"}}`,
		"exec_command, cmd":        `{"tool_name":"exec_command","tool_input":{"cmd":"git reset --hard"}}`,
		"exec_command, cmd argv":   `{"tool_name":"exec_command","tool_input":{"cmd":["bash","-lc","git reset --hard"]}}`,
		"unified_exec, command":    `{"tool_name":"unified_exec","tool_input":{"command":"git reset --hard"}}`,
		"an unknown name with cmd": `{"tool_name":"run_it","tool_input":{"cmd":"git reset --hard"}}`,
	} {
		if reason, _ := verdict(t, HarnessCodex, env, input); !strings.Contains(reason, "needed: reset-hard") {
			t.Errorf("%s: %q", name, reason)
		}
	}
	for name, input := range map[string]string{
		"a null command":    `{"tool_name":"Bash","tool_input":{"command":null}}`,
		"a null cmd":        `{"tool_name":"exec_command","tool_input":{"cmd":null}}`,
		"a null tool_name":  `{"tool_name":null,"tool_input":{"command":"ls"}}`,
		"a null tool_input": `{"tool_name":"Bash","tool_input":null}`,
		"a shell, no key":   `{"tool_name":"shell_command","tool_input":{"workdir":"/x"}}`,
		"a number command":  `{"tool_name":"Bash","tool_input":{"command":1}}`,
	} {
		if reason, ok := verdict(t, HarnessCodex, env, input); !ok || !strings.HasPrefix(reason, laneUnread) {
			t.Errorf("%s: %v %q", name, ok, reason)
		}
	}
	// agy: a null toolCall, name or CommandLine is refused too; Pi: a null command.
	for harness, input := range map[string]string{
		HarnessAgy + " toolCall":    `{"toolCall":null}`,
		HarnessAgy + " CommandLine": `{"toolCall":{"name":"run_command","args":{"CommandLine":null}}}`,
		HarnessPi + " command":      `{"command":null}`,
	} {
		adapter, _, _ := strings.Cut(harness, " ")
		if reason, ok := verdict(t, adapter, env, input); !ok || !strings.HasPrefix(reason, laneUnread) {
			t.Errorf("%s: %v %q", harness, ok, reason)
		}
	}
	// Tools that run no shell command, and git status, still pass.
	for name, input := range map[string]string{
		"apply_patch":                 `{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n git reset --hard"}}`,
		"an mcp tool":                 `{"tool_name":"mcp__x__y","tool_input":{"cmd":"git reset --hard"}}`,
		"an unknown name, no command": `{"tool_name":"view_image","tool_input":{"path":"git.png"}}`,
		"exec_command git status":     `{"tool_name":"exec_command","tool_input":{"cmd":"git status && make"}}`,
	} {
		if reason, ok := verdict(t, HarnessCodex, env, input); !ok || reason != "" {
			t.Errorf("%s: %v %q", name, ok, reason)
		}
	}
}
