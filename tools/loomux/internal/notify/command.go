package notify

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/lane"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/term"
)

// Entry is the multi-call binary's entry name for the notifier itself (mux_notify.py's main: hook, send and the
// command): `loomux --as=loomux-notify hook claude`, the detached sender `loomux --as=loomux-notify send`.
const Entry = "loomux-notify"

// Deps are the notifier's seams; the zero value is the process's own.
type Deps struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Env is the environment (nil: the process's).
	Env shared.Env
	// Self is the argv prefix that runs this notifier's entry (nil: this executable with --as=loomux-notify); the
	// detached sender is Self + "send".
	Self []string
}

func (d Deps) stdin() io.Reader {
	if d.Stdin == nil {
		return os.Stdin
	}
	return d.Stdin
}

func (d Deps) stdout() io.Writer {
	if d.Stdout == nil {
		return os.Stdout
	}
	return d.Stdout
}

func (d Deps) stderr() io.Writer {
	if d.Stderr == nil {
		return os.Stderr
	}
	return d.Stderr
}

// Main is mux_notify.py's main: `hook HARNESS [JSON]` (what the harness hooks run), `send` (the detached sender, the
// job on stdin), else the command.
func Main(argv []string, d Deps) int {
	if len(argv) > 0 && argv[0] == "hook" {
		harness := ""
		if len(argv) > 1 {
			harness = argv[1]
		}
		if _, ok := harnesses[harness]; !ok {
			return 0
		}
		raw := ""
		if len(argv) > 2 {
			raw = argv[2]
		} else if file, ok := d.stdin().(*os.File); !ok || !term.IsTerminal(int(file.Fd())) {
			data, _ := io.ReadAll(d.stdin())
			raw = string(data)
		}
		return hookSafely(harness, raw, d)
	}
	if len(argv) > 0 && argv[0] == "send" {
		data, _ := io.ReadAll(d.stdin())
		raw := string(data)
		if raw == "" {
			raw = "{}"
		}
		value, err := jsonvalue.DecodeString(raw)
		if err != nil {
			return 1
		}
		job, ok := value.(*jsonvalue.Object)
		if !ok {
			job = jsonvalue.NewObject()
		}
		return deliver(job, d.Env)
	}
	return Command(argv, d)
}

// hookSafely is hook with main's guard: a hook never fails the harness.
func hookSafely(harness, raw string, d Deps) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logError("hook "+harness+": "+panicName(recovered), d.Env)
			code = 0
		}
	}()
	return hook(harness, raw, d)
}

// silentLane is whether this process runs in a delegated lane, as shared.LaneCaller counts one (a lane variable, a
// former lane's, or a lane record here naming the caller's pane), that answers to a coordinator: every lane but an
// owner-facing coordinator lane (lane start --owner-facing), which asks the owner in its own pane and so notifies as a
// root does (#490). It refuses `loomux notify on`, `off` and `test`; hook uses quietLane.
func silentLane(env shared.Env) bool {
	name, ok := shared.LaneCaller(env)
	return ok && !ownerFacing(name, env)
}

// quietLane is silentLane for a harness hook: an advisor lane is not quiet either (#545). Its questions and permission
// prompts go to the owner, as an owner-facing lane's do, though it answers to its coordinator and must not switch the
// notifier (silentLane still refuses it there).
func quietLane(env shared.Env) bool {
	name, ok := shared.LaneCaller(env)
	return ok && !ownerFacing(name, env) && !advisor(name, env)
}

// ownerFacing is whether this machine's start record of lane name is an owner-facing coordinator lane's. It fails
// closed: no name, no readable record, or another machine's lane (a pointer) is an ordinary lane.
func ownerFacing(name string, env shared.Env) bool {
	record := localRecord(name, env)
	return lane.OwnerFacing(record) && !record.Truthy("machine")
}

// advisor is whether this machine's start record of lane name is an advisor lane's (class advise, #545), failing
// closed as ownerFacing does.
func advisor(name string, env shared.Env) bool {
	record := localRecord(name, env)
	return lane.AdviseRecord(record) && !record.Truthy("machine")
}

// localRecord is this machine's start record of lane name: nil for a name that is no lane name or an unreadable record.
func localRecord(name string, env shared.Env) *jsonvalue.Object {
	if !shared.LaneDirName.MatchString(name) {
		return nil
	}
	return shared.ReadJSON(shared.LaneFile(name, ".lane", env))
}

// hook is a harness hook: forward the question of a root, an owner-facing lane or an advisor lane, never another lane's.
// It always exits 0 and prints nothing.
func hook(harness, raw string, d Deps) int {
	env := d.Env
	if quietLane(env) {
		return 0
	}
	config, err := loadConfig(configPath(env))
	if err != nil {
		logError(err.Error(), env)
		return 0
	}
	if !config.Enabled {
		return 0
	}
	if len(config.problems()) > 0 {
		logError("notify is on but its config is incomplete: loomux notify status", env)
		return 0
	}
	var payload any = jsonvalue.NewObject()
	if strip(raw) != "" {
		if payload, err = jsonvalue.DecodeString(raw); err != nil {
			return 0
		}
	}
	found := extract(harness, payload)
	if found == nil {
		return 0
	}
	// A Herdr pane wins over a Rex terminal (as the dispatcher picks the backend): Herdr started in a Rex terminal
	// inherits its REX_BLOCK, which is not where this root runs.
	herdrPane, block := "", ""
	if env.Get("HERDR_ENV") == "1" {
		herdrPane = env.Get("HERDR_PANE_ID")
	}
	if herdrPane == "" {
		block = env.Get("REX_BLOCK")
	}
	cwd := found.cwd
	if cwd == "" {
		cwd, err = os.Getwd()
		if err != nil {
			panic(err) // os.getcwd() raises too: main logs it once
		}
	}
	sendJob(jsonvalue.NewObject().Set("harness", found.harness).Set("body", found.body).Set("cwd", cwd).
		Set("kind", found.kind).Set("block", block).Set("herdr_pane", herdrPane), d)
	return 0
}

func masked(topic string) string {
	if runes := []rune(topic); len(runes) > 3 {
		return string(runes[:3]) + "…"
	}
	return "…"
}

func statusReport(config Config, env shared.Env) *jsonvalue.Object {
	found := "not found"
	if config.TokenEnv != "" && token(config, env) != "" {
		found = "found"
	}
	topic := ""
	if config.Topic != "" {
		topic = masked(config.Topic)
	}
	problems := []any{}
	if config.Enabled || config.Server != "" {
		for _, problem := range config.problems() {
			problems = append(problems, problem)
		}
	}
	report := jsonvalue.NewObject().Set("enabled", config.Enabled).Set("config", configPath(env)).
		Set("server_host", config.host()).Set("topic", topic).Set("token_env", config.TokenEnv).Set("token", found).
		Set("priority", config.Priority).Set("problems", problems)
	if data, err := os.ReadFile(filepath.Join(stateDir(env), "last-error")); err == nil {
		report.Set("last_error", strip(string(data)))
	}
	return report
}

// Command is `loomux notify on|off|status|test`.
func Command(argv []string, d Deps) int {
	stdout, stderr, env := d.stdout(), d.stderr(), d.Env
	parser := cli.New(prog, "Forward root-session questions to ntfy (docs/notify.md).")
	parser.Stdout, parser.Stderr = stdout, stderr
	parser.CommandDest = "action"
	var server, topic, tokenEnv string
	var priority int
	var asJSON bool
	on := parser.Command("on", "switch forwarding on (and set the server, topic or token variable)")
	serverOption := on.String(&server, "the ntfy server's URL, e.g. https://ntfy.example.org", "--server")
	topicOption := on.String(&topic, "the topic to publish to (letters, digits, - and _)", "--topic")
	tokenOption := on.String(&tokenEnv, "the variable secrets.zsh exports the token in (default "+defaultTokenEnv+")",
		"--token-env")
	priorityOption := on.Int(&priority, fmt.Sprintf("ntfy priority 1-5 (default %d)", defaultPriority), "--priority")
	parser.Command("off", "switch forwarding off (the settings stay)")
	status := parser.Command("status", "show the state (server host only, topic masked, token found or not)")
	status.Flag(&asJSON, "", "--json")
	parser.Command("test", "send one test message now and wait for the server's answer")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	action := parser.Chosen().Name()
	if action != "status" && silentLane(env) {
		fmt.Fprintf(stderr, "%s: refused inside a lane: notifications are the root sessions'; ask the coordinator\n",
			prog)
		return 1
	}
	config, err := loadConfig(configPath(env))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prog, err)
		return 1
	}
	switch action {
	case "on":
		if serverOption.Given() {
			config.Server = strings.TrimRight(server, "/")
		}
		if topicOption.Given() {
			config.Topic = topic
		}
		if tokenOption.Given() {
			config.TokenEnv = tokenEnv
		}
		if priorityOption.Given() {
			config.Priority = int64(priority)
		}
		config.Enabled = true
		if problems := config.problems(); len(problems) > 0 {
			fmt.Fprintf(stderr, "%s: not switched on: %s\n", prog, strings.Join(problems, "; "))
			return 2
		}
		if err := saveConfig(config, configPath(env)); err != nil {
			return crash(stderr, err)
		}
		if scheme, host := splitURL(config.Server); scheme == "http" && host != "127.0.0.1" && host != "localhost" &&
			host != "::1" {
			fmt.Fprintf(stderr, "%s: warning: %s is plain http: the token and questions travel unencrypted\n", prog,
				config.host())
		}
		found := "not found"
		if token(config, env) != "" {
			found = "found"
		}
		fmt.Fprintf(stdout, "%s: on, server %s, token %s (%s); root sessions, owner-facing lanes and advisor lanes "+
			"forward their questions (other lanes never)\n", prog, config.host(), found, config.TokenEnv)
		return 0
	case "off":
		if _, err := os.Stat(configPath(env)); err != nil {
			fmt.Fprintf(stdout, "%s: off (no config)\n", prog)
			return 0
		}
		config.Enabled = false
		if err := saveConfig(config, configPath(env)); err != nil {
			return crash(stderr, err)
		}
		fmt.Fprintf(stdout, "%s: off\n", prog)
		return 0
	case "status":
		report := statusReport(config, env)
		if asJSON {
			fmt.Fprintln(stdout, jsonvalue.Dump(report))
			return 0
		}
		state := "off"
		if config.Enabled {
			state = "on"
		}
		line := fmt.Sprintf("%s: %s", prog, state)
		if config.Server != "" {
			line += fmt.Sprintf(", server %s, topic %s, token %s (%s), priority %d", report.Str("server_host"),
				report.Str("topic"), report.Str("token"), config.TokenEnv, config.Priority)
		} else {
			line += " (not configured: loomux notify on --server URL --topic NAME)"
		}
		fmt.Fprintln(stdout, line)
		for _, problem := range report.Value("problems").([]any) {
			fmt.Fprintf(stdout, "%s: problem: %s\n", prog, problem)
		}
		if last := report.Str("last_error"); last != "" {
			fmt.Fprintf(stdout, "%s: last error: %s (log: %s)\n", prog, last,
				filepath.Join(stateDir(env), "errors.log"))
		}
		return 0
	}
	// test: sent even while off (that is how a new server is tried), never from a lane that answers to a coordinator
	if problems := config.problems(); len(problems) > 0 {
		fmt.Fprintf(stderr, "%s: cannot test: %s\n", prog, strings.Join(problems, "; "))
		return 2
	}
	err = post(config, message{title: "loomux notify test",
		body: "Test from " + hostname() + ": root-session questions reach this topic.",
		tags: []string{"white_check_mark"}, priority: 3}, env)
	if err != nil {
		fmt.Fprintf(stderr, "%s: test failed: %s\n", prog, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s: test message sent to %s\n", prog, config.host())
	return 0
}

// crash is an unexpected OS error writing the config: Python's traceback, one line here (exit 1).
func crash(stderr io.Writer, err error) int {
	var pathError *os.PathError
	if errors.As(err, &pathError) {
		fmt.Fprintf(stderr, "%s: %s: %s\n", prog, osErrorName(err), err)
	} else {
		fmt.Fprintf(stderr, "%s: %s\n", prog, err)
	}
	return 1
}
