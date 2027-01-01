package lane

// FAKE_AGENT and FAKE_SHELL of tools/mux/tests/fakes/fake_mux_fixtures.py: a harness (claude, codex, pi, agy) that
// answers its login check, reports like the real ones (OSC 7501 with Rex's wall time) and acts on each prompt it reads
// from FAKE_INPUT; this test binary run again (laneFakeEnv=agent, its kind in laneFakeName).

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	laneFakeEnv  = "LANE_TEST_FAKE"
	laneFakeName = "LANE_TEST_FAKE_NAME"
)

// fakeShell is the login shell the runner execs once the harness exits.
const fakeShell = "#!/bin/sh\nfixture_gone() { [ -n \"${FAKE_REX_OWNER:-}\" ] && ! kill -0 \"$FAKE_REX_OWNER\" " +
	"2>/dev/null; }\necho 'fake shell'\nwhile :; do sleep 1; fixture_gone && exit 0; done\n"

// installFakeAgents writes the fake harnesses (wrappers running this test binary as the fake agent) and the shell.
func installFakeAgents(bin string, kinds ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	quoted := "'" + strings.ReplaceAll(self, "'", `'\''`) + "'"
	for _, kind := range kinds {
		script := fmt.Sprintf("#!/bin/sh\n%s=agent %s=%s exec %s \"$@\"\n", laneFakeEnv, laneFakeName, kind, quoted)
		if err := os.WriteFile(filepath.Join(bin, kind), []byte(script), 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(bin, "ksh"), []byte(fakeShell), 0o755)
}

type fakeAgent struct {
	argv   []string
	app    string
	inbox  string
	offset int
}

func (a *fakeAgent) report(state, msg, kind string) {
	pairs := []string{"state=" + state, "app=" + a.app, fmt.Sprintf("t=%.6f", float64(time.Now().UnixNano())/1e9)}
	if kind != "" {
		pairs = append(pairs, "kind="+kind)
	}
	if msg != "" {
		pairs = append(pairs, "msg="+base64.StdEncoding.EncodeToString([]byte(msg)))
	}
	os.Stdout.WriteString("\x1b]7501;" + strings.Join(pairs, ":") + "\x1b\\")
}

func (a *fakeAgent) say(text string) { fmt.Println(text) }

func (a *fakeAgent) trusted() {
	a.say("trusted")
	model := ""
	for at, word := range a.argv[:max(0, len(a.argv)-1)] {
		if word == "--model" || word == "-m" {
			model = a.argv[at+1]
			break
		}
	}
	if model != "" {
		a.say("model " + model)
	} else {
		a.say("Opus 5.5 · Claude Max")
	}
}

// line is the next line of the inbox (waits for it).
func (a *fakeAgent) line() string {
	for {
		data, _ := os.ReadFile(a.inbox)
		text := string(data)
		if a.offset <= len(text) {
			if end := strings.Index(text[a.offset:], "\n"); end >= 0 {
				line := text[a.offset : a.offset+end]
				a.offset += end + 1
				return line
			}
		}
		time.Sleep(50 * time.Millisecond) // sleep poll: the fake agent's next line of input
	}
}

func (a *fakeAgent) waitWhileInbox() {
	for {
		if _, err := os.Stat(a.inbox); err != nil {
			os.Exit(0)
		}
		time.Sleep(500 * time.Millisecond) // sleep poll: the fake agent runs while its inbox exists
	}
}

func (a *fakeAgent) dialog(header, question, extra, mark, footer string, cursor int) {
	a.say(header)
	here, _ := os.Getwd()
	a.say(here)
	a.say(question)
	if extra != "" {
		a.say(extra)
	}
	for index, option := range []string{"Yes, I trust this folder", "No, exit"} {
		prefix := "  "
		if cursor == index {
			prefix = mark + " "
		}
		a.say(prefix + option)
	}
	a.say(footer)
}

// fakeOwnerGuard ends the fake once the suite process (FAKE_REX_OWNER) is gone.
func fakeOwnerGuard() {
	owner, _ := strconv.Atoi(os.Getenv("FAKE_REX_OWNER"))
	if owner == 0 {
		return
	}
	go func() {
		for {
			if syscall.Kill(owner, 0) == syscall.ESRCH {
				os.Exit(0)
			}
			time.Sleep(500 * time.Millisecond) // sleep poll: the fake agent runs while its owner does
		}
	}()
}

func appendLine(path, line string) {
	handle, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(handle, line)
	handle.Close()
}

func waitFor(path string, pause time.Duration) {
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(pause) // sleep poll: until the path exists
	}
}

func sleepUntil(epoch float64) {
	// sleep fake: the fake agent's scripted step at an epoch
	time.Sleep(max(0, seconds(epoch-float64(time.Now().UnixNano())/1e9)))
}

func parseFloat(text string) float64 {
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		panic(err)
	}
	return value
}

// fakeAgentMain is FAKE_AGENT.
func fakeAgentMain(argv []string) int {
	app := os.Getenv(laneFakeName)
	switch {
	case len(argv) >= 2 && ((argv[0] == "auth" && argv[1] == "status") || (argv[0] == "login" && argv[1] == "status")):
		fmt.Println("Logged in")
		return 0
	case len(argv) >= 1 && argv[0] == "models":
		fmt.Println("Gemini 4 Neon (Low)")
		return 0
	case len(argv) >= 2 && argv[0] == "auth" && argv[1] == "check":
		fmt.Println(`{"status": "ready"}`)
		return 0
	}
	a := &fakeAgent{argv: argv, app: app, inbox: os.Getenv("FAKE_INPUT")}
	lane := os.Getenv("LOOMATIC_LANE")
	seen := map[string]any{}
	for _, key := range []string{"LOOMATIC_LANE", "LOOMATIC_LANE_GENERATION", "ENABLE_CLAUDEAI_MCP_SERVERS",
		"CLAUDE_CODE_DISABLE_ARTIFACT", "LOOMATIC_LANE_SHIMS", "PATH", piListener, "OPENAI_API_KEY", PiRouteVar} {
		if value, ok := os.LookupEnv(key); ok {
			seen[key] = value
		} else {
			seen[key] = nil
		}
	}
	gitConfig, former := map[string]string{}, []string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_CONFIG_") {
			gitConfig[key] = value
		}
		if strings.HasPrefix(key, "DOTFILES_LANE") {
			former = append(former, key)
		}
	}
	seen["git_config"], seen["former_lane_keys"] = gitConfig, former
	_, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "lane", lane, ".meta", "lane.json"))
	seen["record_before_start"] = err == nil
	seen["argv"] = argv
	data, _ := json.Marshal(seen)
	os.WriteFile(strings.TrimSuffix(a.inbox, filepath.Ext(a.inbox))+".env", data, 0o644)
	mode := os.Getenv("FAKE_AGENT_MODE_" + strings.ToUpper(app))
	if mode == "" {
		mode = os.Getenv("FAKE_AGENT_MODE")
	}
	if only := os.Getenv("FAKE_START_MODEL"); only != "" && mode == "start-error" && !contains(argv, only) {
		mode = "idle" // the startup error is that model's alone
	}
	if mode == "" {
		mode = "idle"
	}
	fakeOwnerGuard()
	appendLine(filepath.Join(filepath.Dir(a.inbox), "harness.pids"), strconv.Itoa(os.Getpid()))
	if registry := os.Getenv("FAKE_REX_REGISTRY"); registry != "" {
		appendLine(registry, fmt.Sprintf("pgid %d", os.Getpid()))
	}
	if mode == "crash" {
		fmt.Println("error: unknown option --bogus")
		return 2
	}
	here, _ := os.Getwd()
	real, _ := filepath.EvalSymlinks(here)
	if mode == "agy-signin" || mode == "agy-signed-out" {
		a.say("Welcome to the Antigravity CLI. You are currently not signed in.")
		a.say(" ⣷  Signing in...")
		a.report("blocked", "Sign in required", "auth")
		wait := 2.0
		if raw := os.Getenv("FAKE_AGY_SIGNIN_S"); raw != "" {
			wait = parseFloat(raw)
		}
		time.Sleep(seconds(wait)) // sleep fake: the fake agy's scripted sign-in time (FAKE_AGY_SIGNIN_S)
		if mode == "agy-signed-out" {
			a.say("Sign in to use the Antigravity CLI")
			a.say("> Sign in with Google")
			a.waitWhileInbox()
		}
		mode = "agy-trust"
	}
	switch mode {
	case "agy-trust":
		home, _ := os.UserHomeDir()
		savedPath := filepath.Join(home, ".gemini/antigravity-cli/settings.json")
		granted := map[string]bool{}
		readSaved := func() map[string]any {
			saved := map[string]any{}
			if data, err := os.ReadFile(savedPath); err == nil {
				json.Unmarshal(data, &saved)
			}
			return saved
		}
		for _, item := range anyList(readSaved()["trustedWorkspaces"]) {
			granted[fmt.Sprint(item)] = true
		}
		if os.Getenv("FAKE_AGY_IGNORE_SETTINGS") == "" {
			for at, word := range argv[:max(0, len(argv)-1)] {
				if word == "--settings" {
					session := map[string]any{}
					json.Unmarshal([]byte(argv[at+1]), &session)
					for _, item := range anyList(session["trustedWorkspaces"]) {
						granted[fmt.Sprint(item)] = true
					}
				}
			}
		}
		if granted[here] || granted[real] {
			a.say("fake agy ready")
			a.report("idle", "", "")
			break
		}
		cursor := 0
		a.dialog("Accessing workspace:", "Do you trust the contents of this project?",
			"Antigravity CLI requires permission to read, edit, and execute files here.", ">",
			"  ↑/↓ Navigate · enter Confirm", cursor)
		a.report("blocked", "Trust this folder?", "permission")
		for {
			key := a.line()
			if key == "KEY:up" || key == "KEY:down" {
				cursor = 1
				if key == "KEY:up" {
					cursor = 0
				}
				a.dialog("Accessing workspace:", "Do you trust the contents of this project?",
					"Antigravity CLI requires permission to read, edit, and execute files here.", ">",
					"  ↑/↓ Navigate · enter Confirm", cursor)
			} else if key == "" {
				if cursor == 1 {
					return 1
				}
				break
			}
		}
		saved := readSaved()
		saved["trustedWorkspaces"] = append(anyList(saved["trustedWorkspaces"]), real)
		os.MkdirAll(filepath.Dir(savedPath), 0o755)
		data, _ := json.MarshalIndent(saved, "", "  ")
		os.WriteFile(savedPath, data, 0o644)
		a.trusted()
		a.report("idle", "", "")
	case "codex-folder":
		a.codexFolder(here, real)
	case "trust":
		cursor := 1
		show := func() {
			a.dialog("Accessing workspace:", "Quick safety check: Is this a project you created or one you trust?", "",
				"❯", "Enter to confirm · Esc to cancel", cursor)
		}
		show()
		a.report("blocked", "trust this folder", "permission")
		for {
			key := a.line()
			if key == "KEY:up" {
				cursor = 0
				show()
			} else if key == "KEY:down" {
				cursor = 1
				show()
			} else if key == "" {
				if cursor == 1 {
					return 1
				}
				break
			}
		}
		a.trusted()
		a.report("idle", "", "")
	case "codex-trust":
		a.say("> You are in " + here)
		a.say("Do you trust the contents of this directory? Working with untrusted contents comes with higher risk.")
		a.say("› 1. Yes, continue")
		a.say("  2. No, quit")
		a.waitWhileInbox()
	case "start-error":
		a.say("fake agent ready")
		a.report("error", os.Getenv("FAKE_START_TEXT"), "")
	case "start-banner":
		a.say(os.Getenv("FAKE_START_TEXT"))
	case "silent":
		a.say("› Ask Codex to do anything")
	case "scrolled":
		a.say("Do you trust the contents of this directory? (an old dialog, answered long ago)")
		for number := range 30 {
			a.say(fmt.Sprintf("output line %d", number))
		}
		a.say("› Ask Codex to do anything")
	case "deaf":
		a.say("fake agent ready")
		a.report("idle", "", "")
		a.waitWhileInbox()
	default:
		a.say("fake agent ready")
		a.report("idle", "", "")
	}
	if mode == "quota" {
		return a.outOfQuota()
	}
	return a.prompts()
}

// outOfQuota answers each prompt with FAKE_QUOTA_TEXT as its error, the one report of the prompt: once a send has seen
// it submitted, the harness is settled on its quota failure, whatever the machine's timing (no `working` turn to race).
func (a *fakeAgent) outOfQuota() int {
	for {
		prompt := a.line()
		if strings.HasPrefix(prompt, "KEY:") {
			continue
		}
		a.say("> " + prompt)
		a.report("error", os.Getenv("FAKE_QUOTA_TEXT"), "")
	}
}

func anyList(value any) []any {
	items, _ := value.([]any)
	return items
}

func (a *fakeAgent) codexFolder(here, real string) {
	home, _ := os.UserHomeDir()
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	configPath := filepath.Join(codexHome, "config.toml")
	saved, _ := os.ReadFile(configPath)
	granted := map[string]bool{}
	for _, match := range regexp.MustCompile(`(?m)^\[projects\."([^"]+)"\]\ntrust_level = "trusted"$`).FindAllStringSubmatch(string(saved), -1) {
		granted[match[1]] = true
	}
	if os.Getenv("FAKE_CODEX_IGNORE_OVERRIDE") == "" {
		for at, word := range a.argv[:max(0, len(a.argv)-1)] {
			if word == "-c" && strings.HasPrefix(a.argv[at+1], "projects=") {
				for _, match := range regexp.MustCompile(`"([^"]+)"=\{trust_level="trusted"\}`).FindAllStringSubmatch(a.argv[at+1], -1) {
					granted[match[1]] = true
				}
			}
		}
	}
	out, _ := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	common := strings.TrimSpace(string(out))
	root := real
	if strings.HasSuffix(common, "/.git") {
		root, _ = filepath.EvalSymlinks(filepath.Dir(common))
	}
	if granted[here] || granted[real] || granted[root] {
		a.say("fake codex ready")
		a.report("idle", "", "")
		return
	}
	a.say("Folder access")
	a.say(here)
	a.say("Trust this folder? Codex can read, edit, and run files here, subject to your")
	a.say("› 1. Trust and continue")
	a.say("  2. Back to Agent Command Center")
	a.say("  enter continue · esc back · ⌃c quit")
	a.report("blocked", "", "permission")
	for a.line() != "" {
	}
	os.MkdirAll(filepath.Dir(configPath), 0o755)
	appendLine(configPath, fmt.Sprintf("\n[projects.\"%s\"]\ntrust_level = \"trusted\"", root))
	a.trusted()
	a.report("idle", "", "")
}

// prompts acts on each prompt.
func (a *fakeAgent) prompts() int {
	for {
		prompt := a.line()
		if strings.HasPrefix(prompt, "KEY:") {
			continue
		}
		a.say("> " + prompt)
		switch {
		case prompt == "exit":
			return 0
		case strings.HasPrefix(prompt, "block:"):
			a.report("working", "", "")
			a.report("blocked", prompt[6:], "permission")
			continue
		case strings.HasPrefix(prompt, "banner:"):
			time.Sleep(200 * time.Millisecond) // sleep fake: the fake agent's scripted pause before its banner
			a.say(prompt[7:])
			continue
		}
		a.report("working", "", "")
		switch {
		case strings.HasPrefix(prompt, "work:") || strings.HasPrefix(prompt, "at:"):
			parts := strings.SplitN(prompt, ":", 4)
			if parts[0] == "work" {
				time.Sleep(seconds(parseFloat(parts[1]))) // sleep fake: the fake agent's scripted work time (work:N)
			} else {
				sleepUntil(parseFloat(parts[1]))
			}
			appendLine(parts[2], parts[3])
			a.report("done", "", "")
			a.report("idle", "", "")
		case strings.HasPrefix(prompt, "hold:"):
			parts := strings.SplitN(prompt, ":", 5)
			os.WriteFile(parts[1], []byte("working"), 0o644)
			waitFor(parts[2], 20*time.Millisecond)
			appendLine(parts[3], parts[4])
			a.report("done", "", "")
			a.report("idle", "", "")
		case strings.HasPrefix(prompt, "both:"):
			parts := strings.SplitN(prompt, ":", 5)
			sleepUntil(parseFloat(parts[1]))
			appendLine(parts[3], parts[4])
			waitFor(parts[2], 50*time.Millisecond)
			a.report("done", "", "")
			a.report("idle", "", "")
		case strings.HasPrefix(prompt, "early:"):
			parts := strings.SplitN(prompt, ":", 4)
			appendLine(parts[2], parts[3])
			waitFor(parts[1], 50*time.Millisecond)
			a.report("done", "", "")
			a.report("idle", "", "")
		case strings.HasPrefix(prompt, "error:"):
			time.Sleep(200 * time.Millisecond) // sleep fake: the fake agent's scripted pause before its error
			a.report("error", prompt[6:], "")
		case strings.HasPrefix(prompt, "say:"):
			time.Sleep(200 * time.Millisecond) // sleep fake: the fake agent's scripted pause
			a.say(prompt[4:])
			a.report("idle", "", "")
		default:
			time.Sleep(200 * time.Millisecond) // sleep fake: the fake agent's scripted pause
			a.report("idle", "", "")
		}
	}
}
