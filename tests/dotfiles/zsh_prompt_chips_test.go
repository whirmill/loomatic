package dotfiles

// The zsh prompt's chips (#543): dotfiles/zsh/.p10k.zsh sourced in a bare zsh (no Powerlevel10k, no terminal), its
// parameters read back. The tones and the colour rule of its header live here: for another theme or tone, change the
// tables below, run the test and copy the _p10k_chip pairs it reports into the file.

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const (
	merinoBackground = "#0d1117"
	merinoText       = "#e6edf3"
	promptDim        = "#8f959b" // merinoText mixed 60% into merinoBackground
	promptParents    = "#9aa0a6" // the directory's parents, on its chip
	minContrast      = 4.5
)

// chipTones is every chip: its tone (Merino Dark's text, dim and ANSI 1-6, the context tan, a technology's colour) and
// the segments, or segment states, it tints.
var chipTones = map[string][]string{
	merinoText: {"OS_ICON", "DIR", "TODO", "TIMEWARRIOR", "MISE_DENO"},
	"#ff7b72":  {"STATUS_ERROR", "STATUS_ERROR_SIGNAL", "STATUS_ERROR_PIPE", "VCS_CONFLICTED", "CONTEXT_ROOT"},
	"#3fb950":  {"STATUS_OK", "STATUS_OK_PIPE", "VCS_CLEAN", "NODEENV", "AWS_EB_ENV", "VIM_SHELL"},
	"#d29922": {"VCS_UNTRACKED", "VCS_MODIFIED", "COMMAND_EXECUTION_TIME", "DIRENV", "HASKELL_STACK", "TOOLBOX",
		"MIDNIGHT_COMMANDER", "RANGER", "PER_DIRECTORY_HISTORY_GLOBAL"},
	"#58a6ff": {"AZURE", "GCLOUD", "GOOGLE_APP_CRED", "VIRTUALENV", "ANACONDA", "NIX_SHELL",
		"CHEZMOI_SHELL", "NORDVPN"},
	"#bc8cff": {"KUBECONTEXT", "PER_DIRECTORY_HISTORY_LOCAL"},
	"#39c5cf": {"BACKGROUND_JOBS", "NNN", "LF", "XPLR", "TASKWARRIOR", "MISE"},
	"#d7af87": {"CONTEXT"},
	promptDim: {"VCS_LOADING", "MISE_MISSING"}, // a pinned mise tool that is not installed
	"#ff9900": {"AWS"},
	"#5fa04e": {"MISE_NODE"},
	"#ffd43b": {"MISE_PYTHON"},
	"#cc342d": {"MISE_RUBY"},
	"#00add8": {"MISE_GO"},
	"#dea584": {"MISE_RUST"},
	"#ed8b00": {"MISE_JAVA"},
	"#fbf0df": {"MISE_BUN"},
	"#777bb4": {"MISE_PHP"},
	"#51a0cf": {"MISE_LUA"},
	"#0298c3": {"MISE_PERL"},
	"#a27cb5": {"MISE_ELIXIR"},
	"#e0446b": {"MISE_ERLANG"},
	"#dc322f": {"MISE_SCALA"},
	"#f05138": {"MISE_SWIFT"},
	"#9558b2": {"MISE_JULIA"},
	"#8f7fd0": {"MISE_HASKELL"},
	"#a27de0": {"MISE_TERRAFORM", "TERRAFORM"},
	"#8b6cf0": {"MISE_DOTNET"},
	"#42a5f5": {"MISE_FLUTTER"},
	"#c71a36": {"MISE_MAVEN"},
}

func channels(t testing.TB, hex string) [3]int {
	t.Helper()
	value, err := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	if err != nil || len(hex) != 7 {
		t.Fatalf("%q is no #rrggbb colour", hex)
	}
	return [3]int{int(value >> 16), int(value >> 8 & 0xff), int(value & 0xff)}
}

// mix is percent of colour over the rest of base, channel by channel, in integers: a tie rounds up on every machine.
func mix(t testing.TB, colour, base string, percent int) string {
	t.Helper()
	a, b := channels(t, colour), channels(t, base)
	out := "#"
	for i := range a {
		out += fmt.Sprintf("%02x", (a[i]*percent+b[i]*(100-percent)+50)/100)
	}
	return out
}

// contrast is WCAG 2's contrast ratio of two colours.
func contrast(t testing.TB, one, other string) float64 {
	t.Helper()
	luminance := func(hex string) float64 {
		sum := 0.0
		for i, value := range channels(t, hex) {
			channel := float64(value) / 255
			if channel <= 0.03928 {
				channel /= 12.92
			} else {
				channel = math.Pow((channel+0.055)/1.055, 2.4)
			}
			sum += channel * [3]float64{0.2126, 0.7152, 0.0722}[i]
		}
		return sum
	}
	a, b := luminance(one), luminance(other)
	return (max(a, b) + 0.05) / (min(a, b) + 0.05)
}

// chipColours is the header's rule: the block and the text a tone gives.
func chipColours(t testing.TB, tone string) (block, text string) {
	t.Helper()
	block, text = mix(t, tone, merinoBackground, 14), tone
	for step := 1; step <= 10 && contrast(t, text, block) < minContrast; step++ {
		text = mix(t, merinoText, tone, step*10)
	}
	return block, text
}

// promptShell runs script in a bare zsh after it sourced the prompt file, with home's bin first on PATH. It sources a
// copy: the test reads the file itself, so go test's cache sees its changes, which it would not in a child process.
func promptShell(t *testing.T, home, script string, extra ...string) string {
	t.Helper()
	prompt := writeFile(t, filepath.Join(home, ".p10k.zsh"), readFile(t, repoPath(t, "dotfiles/zsh/.p10k.zsh")), 0o644)
	env := callerEnv(t).without("COLORTERM", "__MISE_SESSION").with("HOME="+home, "ZDOTDIR="+home, "TERM=xterm-256color",
		"PATH="+filepath.Join(home, "bin")+string(os.PathListSeparator)+gokit.SystemPath()).with(extra...)
	done := runDetached(t, home, env.list(), "", zshPath(t), "-fc", `source "$1"; `+script, "zsh", prompt)
	if done.code != 0 || done.stderr != "" {
		t.Fatalf("source .p10k.zsh: exit %d: %s%s", done.code, done.stdout, done.stderr)
	}
	return done.stdout
}

var zshEscape = regexp.MustCompile(`\\u[0-9A-Fa-f]{4}|\\U[0-9A-Fa-f]{8}`)

// promptParameters is what the file sets, without the POWERLEVEL9K_ prefix: \u escapes decoded as Powerlevel10k does,
// an array's elements joined with a space.
func promptParameters(t *testing.T) map[string]string {
	t.Helper()
	output := promptShell(t, tempRoot(t), `for k in ${(k)parameters[(I)POWERLEVEL9K_*]}; do print -rN -- $k "${(j: :)${(P)k}}"; done`)
	fields := strings.Split(strings.TrimSuffix(output, "\x00"), "\x00")
	if len(fields) < 200 || len(fields)%2 != 0 {
		t.Fatalf("unreadable parameters: %q", output)
	}
	found := map[string]string{}
	for i := 0; i < len(fields); i += 2 {
		found[strings.TrimPrefix(fields[i], "POWERLEVEL9K_")] = zshEscape.ReplaceAllStringFunc(fields[i+1], func(escape string) string {
			code, _ := strconv.ParseInt(escape[2:], 16, 32)
			return string(rune(code))
		})
	}
	return found
}

func TestPromptChipColours(t *testing.T) {
	parameters := promptParameters(t)
	known := map[string]bool{}
	for tone, names := range chipTones {
		block, text := chipColours(t, tone)
		if ratio := contrast(t, text, block); ratio < minContrast {
			t.Errorf("tone %s: %s on %s is %.2f:1, under %.1f:1", tone, text, block, ratio, minContrast)
		}
		for _, name := range names {
			known[name] = true
			if action := parameters["VCS_ACTIONFORMAT_FOREGROUND"]; strings.HasPrefix(name, "VCS_") && name != "VCS_LOADING" {
				if !strings.HasPrefix(action, "#") { // " | merge", in the chip: Powerlevel10k's default is the terminal's red
					t.Errorf("VCS_ACTIONFORMAT_FOREGROUND is %q, no fixed colour", action)
				} else if ratio := contrast(t, action, block); ratio < minContrast {
					t.Errorf("VCS_ACTIONFORMAT_FOREGROUND %s on %s's %s is %.2f:1, under %.1f:1", action, name, block, ratio, minContrast)
				}
			}
			want := map[string]string{"BACKGROUND": block, "FOREGROUND": text, "VISUAL_IDENTIFIER_COLOR": text,
				"PREFIX": "%k%F{" + block + "}\ue0b6%K{" + block + "}%F{" + text + "}", "SUFFIX": "%k%F{" + block + "}\ue0b4"}
			if name == "DIR" { // the path's parents are dimmer than its anchors, which have the chip's text
				want["FOREGROUND"], want["SHORTENED_FOREGROUND"], want["ANCHOR_FOREGROUND"] = promptParents, promptParents, text
				if ratio := contrast(t, promptParents, block); ratio < minContrast {
					t.Errorf("the directory's parents: %s on %s is %.2f:1, under %.1f:1", promptParents, block, ratio, minContrast)
				}
			}
			for part, value := range want {
				if got, set := parameters[name+"_"+part]; !set || got != value {
					t.Errorf("%s_%s is %q, not %q: the tone %s gives _p10k_chip '%s' '%s' %s", name, part, got, value, tone, block, text, name)
				}
			}
		}
	}
	// No chip outside the table, whose contrast nothing would check.
	for key, value := range parameters {
		if name, isPrefix := strings.CutSuffix(key, "_PREFIX"); isPrefix && strings.Contains(value, "\ue0b6") && !known[name] {
			t.Errorf("%s is a chip that chipTones does not list", name)
		}
	}
	// Every segment shown is a chip, itself or in its states, but the time and the prompt character.
	plain := []string{"newline", "time", "prompt_char"}
	for _, segment := range strings.Fields(parameters["LEFT_PROMPT_ELEMENTS"] + " " + parameters["RIGHT_PROMPT_ELEMENTS"]) {
		name, isChip := strings.ToUpper(segment), false
		for chip := range known {
			isChip = isChip || chip == name || strings.HasPrefix(chip, name+"_")
		}
		if isChip == slices.Contains(plain, segment) {
			t.Errorf("segment %s: chip %v", segment, isChip)
		}
	}
	if dim := mix(t, merinoText, merinoBackground, 60); dim != promptDim {
		t.Errorf("dim text is %s, not %s", dim, promptDim)
	}
}

func TestPromptSettings(t *testing.T) {
	parameters := promptParameters(t)
	infra := "terraform|tofu|pulumi|terragrunt"
	want := map[string]string{
		"MODE": "nerdfont-v3", "ICON_BEFORE_CONTENT": "true",
		"LEFT_PROMPT_ELEMENTS":   "os_icon dir vcs newline prompt_char",
		"LEFT_SEGMENT_SEPARATOR": "%k ", "RIGHT_SEGMENT_SEPARATOR": "%k ", "LEFT_SUBSEGMENT_SEPARATOR": "%k ", "RIGHT_SUBSEGMENT_SEPARATOR": "%k ",
		"LEFT_LEFT_WHITESPACE": "", "LEFT_RIGHT_WHITESPACE": "", "RIGHT_LEFT_WHITESPACE": "", "RIGHT_RIGHT_WHITESPACE": "",
		"LEFT_MIDDLE_WHITESPACE": " ", "RIGHT_MIDDLE_WHITESPACE": " ", "MULTILINE_FIRST_PROMPT_GAP_CHAR": " ",
		"TIME_BACKGROUND": "", "TIME_PREFIX": "", "TIME_FOREGROUND": promptDim, "TIME_VISUAL_IDENTIFIER_COLOR": promptDim,
		"SHORTEN_STRATEGY": "truncate_to_unique", "SHORTEN_DELIMITER": "…", "DIR_MAX_LENGTH": "40", "DIR_ANCHOR_BOLD": "true",
		"PROMPT_CHAR_OK_VIINS_CONTENT_EXPANSION": "%B❯%b", "PROMPT_CHAR_ERROR_VICMD_CONTENT_EXPANSION": "%B❮%b",
		"PROMPT_CHAR_OK_VIINS_FOREGROUND": "#3fb950", "PROMPT_CHAR_ERROR_VIINS_FOREGROUND": "#ff7b72",
		"KUBECONTEXT_SHOW_ON_COMMAND": "kubectl|helm|kubens|kubectx|oc|istioctl|kogito|k9s|helmfile|flux|fluxctl|stern|kubeseal|" +
			"skaffold|kubent|kubecolor|cmctl|sparkctl|argocd|kustomize",
		"AWS_SHOW_ON_COMMAND": "aws|awless|cdk|" + infra, "AZURE_SHOW_ON_COMMAND": "az|" + infra,
		"VCS_CONFLICTED_STATE":   "true", // else Powerlevel10k never uses the VCS_CONFLICTED chip
		"GCLOUD_SHOW_ON_COMMAND": "gcloud|gcs|gsutil", "GOOGLE_APP_CRED_SHOW_ON_COMMAND": infra,
		"DIRENV_ICON": "\U000F08AC", // a folder with a key (nf-md-folder_key), not Powerlevel10k's ▼
		// A failed command shows its code, a signal its short name: ✘ (nf-md-close_thick) and ⚡ (nf-md-flash) in place of
		// p10k's ↵, which the font lacks.
		"STATUS_ERROR": "true", "STATUS_VERBOSE_SIGNAME": "false", "CARRIAGE_RETURN_ICON": "\U000F1398",
		"STATUS_ERROR_SIGNAL_CARRIAGE_RETURN_ICON": "\U000F0241",
		"TIME_UPDATE_ON_COMMAND":                   "true", "BACKGROUND_JOBS_VERBOSE": "true",
		// GKE and EKS by their cluster's name, the namespace kept (KUBECONTEXT_SHORTEN would drop it)
		"KUBECONTEXT_CONTENT_EXPANSION": "${P9K_KUBECONTEXT_CLOUD_CLUSTER:-${P9K_KUBECONTEXT_NAME}}" +
			"${${:-/$P9K_KUBECONTEXT_NAMESPACE}:#/(default|$P9K_KUBECONTEXT_NAME)}",
		"FLUTTER_ICON": "\uE7DD", "TODO_ICON": "\U000F0135", "GRADLE_ICON": "\uE7F2", "KOTLIN_ICON": "\uE81B",
		"PNPM_ICON": "\uE865", "YARN_ICON": "\uE8EC", "HELM_ICON": "\uE7FB", "KUBECTL_ICON": "\U000F10FE",
	}
	for name, value := range want {
		if got, set := parameters[name]; !set || got != value {
			t.Errorf("%s is %q (set %v), not %q", name, got, set, value)
		}
	}
	if right := parameters["RIGHT_PROMPT_ELEMENTS"]; !strings.HasPrefix(right, "status command_execution_time mise ") {
		t.Errorf("mise does not follow command_execution_time: %s", right)
	}
	for _, name := range []string{"TIME_SUFFIX", "PROMPT_CHAR_OK_VIVIS_CONTENT_EXPANSION", "PROMPT_CHAR_OK_VIOWR_CONTENT_EXPANSION",
		"KUBECONTEXT_SHORTEN"} {
		if value, set := parameters[name]; set {
			t.Errorf("%s is set, to %q", name, value)
		}
	}
}

// The dropped right side on a line of its own: the parameter expanded as Powerlevel10k does, on its private names.
func TestPromptWrapsTheRightSide(t *testing.T) {
	// COLUMNS as Powerlevel10k sets it while a prompt expands: 0, without a terminal, would hang zsh's width test.
	const expand = `; COLUMNS=1024; setopt extended_glob; v=${(g::)POWERLEVEL9K_MULTILINE_LAST_PROMPT_PREFIX}; print -rn -- "[${(e)v}]"`
	for name, test := range map[string]struct{ state, want string }{
		"no room":              {"_p9k__m=-1 _p9k__rprompt=RIGHT", "[RIGHT%b%k%f\n]"},
		"it fits":              {"_p9k__m=0 _p9k__rprompt=RIGHT", "[]"},
		"nothing on the right": {"_p9k__m=-1 _p9k__rprompt=", "[]"},
		"line 1 hidden":        {"_p9k__m=-1 _p9k__rprompt=RIGHT _p9k__1=", "[]"},
		"names gone":           {":", "[]"},
		"nounset, names gone":  {"setopt nounset", "[]"},
		"nounset, no rprompt":  {"setopt nounset; _p9k__m=-1", "[]"},
		"nounset, no room":     {"setopt nounset; _p9k__m=-1 _p9k__rprompt=RIGHT", "[RIGHT%b%k%f\n]"},
		"nothing visible":      {"_p9k__m=-1 _p9k__rprompt='%{%}%b%k%f'", "[]"}, // every right segment hidden
		"a chip":               {"_p9k__m=-1 _p9k__rprompt='%K{#2b3036}%F{#e6edf3}x%k%f'", "[%K{#2b3036}%F{#e6edf3}x%k%f%b%k%f\n]"},
	} {
		if got := promptShell(t, tempRoot(t), test.state+expand); got != test.want {
			t.Errorf("%s: %q, not %q", name, got, test.want)
		}
	}
}

func TestPromptNearcolorWithoutTruecolor(t *testing.T) {
	for colorterm, want := range map[string]string{"truecolor": "0", "24bit": "0", "": "1"} {
		if got := promptShell(t, tempRoot(t), `zmodload -e zsh/nearcolor && print -n 1 || print -n 0`, "COLORTERM="+colorterm); got != want {
			t.Errorf("COLORTERM=%q: nearcolor loaded %s, not %s", colorterm, got, want)
		}
	}
}

// The instant prompt is drawn by .zshrc before it sources .p10k.zsh: nearcolor is loaded by then too, but not where
// env.zsh later declares truecolor, whose real prompt it would leave in 256 colours.
func TestInstantPromptNearcolorWithoutTruecolor(t *testing.T) {
	for _, test := range []struct{ term, colorterm, want string }{
		{"screen-256color", "", "instant=1 end=1"},
		{"xterm-256color", "no", "instant=1 end=1"},
		{"screen-256color", "truecolor", "instant=0 end=0"},
		{"xterm-256color", "24bit", "instant=0 end=0"},
		{"xterm-256color", "", "instant=0 end=0"},
	} {
		home := tempRoot(t)
		env := zshFixture(t, home).without("COLORTERM").with("TERM=" + test.term)
		if test.colorterm != "" {
			env["COLORTERM"] = test.colorterm
		}
		user := runZsh(t, []string{"-fc", "print -rn -- ${(%):-%n}"}, env, false, home)
		writeFile(t, filepath.Join(home, ".cache/p10k-instant-prompt-"+user+".zsh"), "zmodload -e zsh/nearcolor; instant=$((!$?))\n", 0o644)
		writeFile(t, filepath.Join(home, ".p10k.zsh"), readFile(t, repoPath(t, "dotfiles/zsh/.p10k.zsh")), 0o644)
		output := runZsh(t, []string{"-ic", "zmodload -e zsh/nearcolor; print -r -- instant=$instant end=$((!$?))"}, env, true, home)
		if !strings.Contains(output, test.want) {
			t.Errorf("TERM=%s COLORTERM=%q: %q, not %q", test.term, test.colorterm, output, test.want)
		}
	}
}

// promptMiseShell runs script with a fake mise, which logs its calls and prints $HOME/tools, and a p10k that prints
// the segments prompt_mise asks for.
func promptMiseShell(t *testing.T, tools, script string) (output string, calls []string) {
	t.Helper()
	home := tempRoot(t)
	writeFile(t, filepath.Join(home, "bin/mise"), "#!/bin/sh\necho \"offline=$MISE_OFFLINE $*\" >> \"$HOME/calls\"\n"+
		"echo 'mise WARN noise' >&2\ncat \"$HOME/tools\" || exit 1\n", 0o755)
	if tools != "" {
		writeFile(t, filepath.Join(home, "tools"), tools, 0o644)
	}
	writeFile(t, filepath.Join(home, "other/file"), "", 0o644)
	output = promptShell(t, home, `p10k() { print -r -- "${(j:|:)@}" }; `+script)
	if exists(filepath.Join(home, "calls")) {
		calls = lines(readFile(t, filepath.Join(home, "calls")))
	}
	return output, calls
}

func TestPromptMiseSegments(t *testing.T) {
	output, calls := promptMiseShell(t, "node                24.24.0            ~/p/mise.toml  24\n"+
		"node                22.24.0            ~/p/mise.toml  22\ndeno                2.1.0 (missing)    ~/p/mise.toml  2\n"+
		"aqua:astral-sh/uv   0.1.0              ~/p/mise.toml  0.1.0\n1password           2%F                ~/p/mise.toml  2\n"+
		"maven               3.9.6              ~/p/mise.toml  3.9.6\nnpm:@scope/my-tool  1.0.0              ~/p/mise.toml  1\n"+
		"kotlin              2.3.0              ~/p/mise.toml  2\nnpm:@scope/my-tool  2.0.0 (missing)    ~/p/mise.toml  2\n",
		`prompt_mise; print -r -- "$POWERLEVEL9K_DENO_ICON$POWERLEVEL9K_BUN_ICON$POWERLEVEL9K_MAVEN_ICON"`)
	// A tool without an icon shows its own name, not the upper-case state its parameters need; a pinned version mise has
	// not installed is the dim MISSING chip, with the tool's icon or name.
	want := "segment|-s|NODE|-r|-i|NODE_ICON|-t|24.24.0\nsegment|-s|NODE|-r|-i|NODE_ICON|-t|22.24.0\n" +
		"segment|-s|MISSING|-r|-i|DENO_ICON|-t|2.1.0\nsegment|-s|UV|-t|uv 0.1.0\nsegment|-s|X1PASSWORD|-t|1password 2%%F\n" +
		"segment|-s|MAVEN|-r|-i|MAVEN_ICON|-t|3.9.6\nsegment|-s|MY_TOOL|-t|my-tool 1.0.0\n" +
		"segment|-s|KOTLIN|-r|-i|KOTLIN_ICON|-t|2.3.0\nsegment|-s|MISSING|-t|my-tool 2.0.0\n" +
		`\uE7C0\uE76F\uE82C` + "\n"
	if output != want {
		t.Errorf("segments:\n%s\nnot:\n%s", output, want)
	}
	if !slices.Equal(calls, []string{"offline=1 ls --current --no-global --no-truncate"}) {
		t.Errorf("mise calls: %q", calls)
	}
}

// The mise tools with an icon of their own: each is in _prompt_mise_icons (else the segment shows its name) and the ones
// set in the file have their glyph (#638: maven, gradle, kotlin, pnpm, yarn, helm, kubectl).
func TestPromptMiseIcons(t *testing.T) {
	icons := strings.Fields(promptShell(t, tempRoot(t), `print -r -- $_prompt_mise_icons`))
	for _, name := range []string{"NODE", "JAVA", "DENO", "BUN", "FLUTTER", "MAVEN", "GRADLE", "KOTLIN", "PNPM", "YARN", "HELM", "KUBECTL"} {
		if !slices.Contains(icons, name) {
			t.Errorf("%s is not in _prompt_mise_icons %v", name, icons)
		}
	}
	parameters := promptParameters(t)
	for _, name := range []string{"MAVEN", "GRADLE", "KOTLIN", "PNPM", "YARN", "HELM", "KUBECTL", "FLUTTER"} {
		if parameters[name+"_ICON"] == "" {
			t.Errorf("%s_ICON is not set", name)
		}
	}
}

// mise runs again only for another directory or another __MISE_SESSION (its configuration changed), or without one.
func TestPromptMiseCache(t *testing.T) {
	for name, test := range map[string]struct {
		script string
		calls  int
	}{
		"same session":      {"__MISE_SESSION=a; prompt_mise; prompt_mise; prompt_mise", 1},
		"changed session":   {"__MISE_SESSION=a; prompt_mise; __MISE_SESSION=b; prompt_mise; prompt_mise", 2},
		"changed directory": {"__MISE_SESSION=a; prompt_mise; cd other; prompt_mise; prompt_mise", 2},
		"no session":        {"prompt_mise; prompt_mise", 2},
	} {
		if _, calls := promptMiseShell(t, "node 24.24.0\n", test.script); len(calls) != test.calls {
			t.Errorf("%s: %d calls of mise, not %d", name, len(calls), test.calls)
		}
	}
	output, _ := promptMiseShell(t, "node 1\n", `__MISE_SESSION=a; prompt_mise; print node 2 > ~/tools; __MISE_SESSION=b; prompt_mise`)
	if rows := lines(output); len(rows) != 2 || !strings.HasSuffix(rows[0], "|1") || !strings.HasSuffix(rows[1], "|2") {
		t.Errorf("a changed session shows %q", rows)
	}
}

// Without mise, or when it fails, the segment is absent and silent (promptShell fails on any error output).
func TestPromptMiseAbsent(t *testing.T) {
	if output, calls := promptMiseShell(t, "node 24.24.0\n", "path=(); prompt_mise"); output != "" || calls != nil {
		t.Errorf("without mise: %q, calls %q", output, calls)
	}
	if output, calls := promptMiseShell(t, "", "prompt_mise"); output != "" || len(calls) != 1 {
		t.Errorf("with a failing mise: %q, calls %q", output, calls)
	}
}
