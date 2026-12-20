package checks

// The live smoke of each loomux provider (Rex, Herdr) against the real multiplexer (#211), and its offline Herdr part
// (the former check_provider_smoke.py, check_herdr_runtime.py and checkout_loomux.py, ported with the installer, #311).
//
//	check check_provider_smoke.py --provider herdr|rex [--write]
//	check check_herdr_runtime.py
//
// It never starts, stops or restarts a server, and without --write it changes nothing. It contacts the running server,
// so only `installer/sync verify --live` runs it (with --write, for each backend this home has); bare verify runs
// check_herdr_runtime.py, its offline part (the CLI help, `herdr config check` on the managed config, the installed
// loomux binary and the herdr component's links to it, skipped where the install record lists no mux component). The
// provider calls run in the loomux binary of this checkout (`loomux --as=provider-smoke`), built with the real user's
// pinned Go and module cache, read-only and offline (BuildCheckoutLoomux): never the home's installed one.
//
// --provider herdr: after every Herdr bump the helpers call only the CLI commands, flags, usages and values listed
// here and lane the event subscriptions below. Inside Herdr its own server (the current pane); outside Herdr the one
// `herdr status server --json` finds running (its first pane), or the CLI help only when none runs. --provider rex: the
// Rex provider's read-only primitives against the server `rex whoami` reaches (never autostarted). --write: in a
// scratch state directory, `loomux-job run`, `wait --foreground`, `status --json`, `clean` of a job and
// `loomux-service start` (--ready on its marker, never in its command line), `list`, `stop` of a service, in the
// caller's own session or workspace; everything it opens it closes, on a failure too.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
)

const (
	providerPrefix = "[check_provider_smoke] "
	herdrSync      = "installer/sync install --yes --skip-dependency-install"
	herdrConfig    = ".config/herdr/config.toml"
	herdrConfigSrc = "dotfiles/herdr/.config/herdr/config.toml"
	loomuxBinary   = ".local/bin/loomux"
	// GivenLoomux names a prebuilt loomux to use instead of building this checkout's (the tests' fake).
	GivenLoomux = "LOOMATIC_CHECK_LOOMUX"
	// LoomuxInstall is the explicit install that puts the pinned Go and the module cache in place.
	LoomuxInstall = "installer/sync install --yes --components mux"
)

// HerdrCLI is command -> the flags the helpers pass.
var HerdrCLI = []struct {
	Command []string
	Flags   []string
}{
	{[]string{"agent", "prompt"}, []string{"--wait", "--until", "--timeout"}},
	{[]string{"agent", "wait"}, []string{"--until", "--timeout"}},
	{[]string{"agent", "start"}, []string{"--kind", "--pane", "--timeout"}},
	{[]string{"agent", "get"}, nil},
	{[]string{"agent", "read"}, []string{"--source"}},
	{[]string{"agent", "rename"}, nil},
	{[]string{"agent", "send-keys"}, nil},
	{[]string{"workspace", "create"}, []string{"--label", "--cwd", "--env", "--no-focus"}},
	{[]string{"workspace", "list"}, nil},
	{[]string{"tab", "create"}, []string{"--workspace", "--label", "--cwd", "--env", "--no-focus"}},
	{[]string{"tab", "list"}, []string{"--workspace"}},
	{[]string{"tab", "rename"}, nil},
	{[]string{"tab", "focus"}, nil},
	{[]string{"pane", "list"}, []string{"--workspace"}},
	{[]string{"pane", "rename"}, nil},
	{[]string{"pane", "close"}, nil},
	{[]string{"pane", "current"}, []string{"--current"}},
	{[]string{"pane", "get"}, nil},
	{[]string{"pane", "run"}, nil},
	{[]string{"pane", "wait-output"}, []string{"--regex", "--source", "--timeout"}},
	{[]string{"pane", "process-info"}, []string{"--pane"}},
	{[]string{"pane", "send-keys"}, nil},
	{[]string{"pane", "send-text"}, nil},
	{[]string{"pane", "read"}, []string{"--source", "--lines"}},
	{[]string{"plugin", "link"}, nil},
	{[]string{"plugin", "unlink"}, nil},
	{[]string{"plugin", "list"}, []string{"--json"}},
	{[]string{"notification", "show"}, []string{"--body", "--sound"}},
	{[]string{"machine", "list"}, []string{"--json"}},
	{[]string{"machine", "status"}, []string{"--json"}},
	{[]string{"status", "server"}, []string{"--json"}},
	{[]string{"session", "list"}, []string{"--json"}},
	{[]string{"config", "check"}, nil},
	{[]string{"pane", "report-metadata"}, []string{"--source", "--title", "--state-label", "--clear-title",
		"--clear-state-labels"}},
}

// HerdrUsage is command -> its usage line as the Herdr provider passes its arguments (positional, in this order),
// pinned to the --help of the pinned herdr.
var HerdrUsage = map[string]string{
	"pane send-text": "Usage: herdr pane send-text <PANE_ID> <TEXT>",
	"pane send-keys": "Usage: herdr pane send-keys <PANE_ID> <KEY>...",
	"pane read":      "Usage: herdr pane read [OPTIONS] <PANE_ID>",
}

// HerdrValues is (group, verb, flag) -> the values the helpers pass.
var HerdrValues = []struct {
	Group, Verb, Flag string
	Values            []string
}{
	{"pane", "read", "--source", []string{"recent"}},
	{"agent", "wait", "--until", []string{"idle", "working", "blocked", "done", "unknown"}},
	{"agent", "read", "--source", []string{"recent-unwrapped"}},
	{"agent", "start", "--kind", []string{"claude", "codex", "pi", "agy"}},
}

// HerdrSubscriptions is the events.subscribe subscriptions herdr_events documents (pane-scoped ones take a pane).
var HerdrSubscriptions = []string{"pane.agent_status_changed", "pane.exited", "pane.closed", "pane.moved",
	"pane.updated", "pane.output_matched"}

var (
	herdrPlugins  = []string{"loomatic.autoname", "loomatic.laneguard"}
	optionalField = []string{"label", "agent_session"} // JSON fields a row carries only when set
	// The herdr component's former command names, links to loomux installed for one release (#334).
	herdrLinks = []string{".local/bin/herdr-service", ".local/bin/herdr-job"}
	spaces     = regexp.MustCompile(`\s+`)
)

// providerStop is a failed check: its message, exit 1.
type providerStop struct{ message string }

func (p providerStop) Error() string { return p.message }

func stopf(format string, args ...any) { panic(providerStop{fmt.Sprintf(format, args...)}) }

type providerSmoke struct {
	deps  Deps
	env   []string
	built []string // the scratch directories of the loomux binaries this run built
}

func (s *providerSmoke) getenv(name string) string { value, _ := s.deps.getenv(name); return value }

// herdr runs the herdr on PATH (30 s), failing on a non-zero exit; its stdout.
func (s *providerSmoke) herdr(args ...string) string {
	binary := s.deps.which("herdr")
	if binary == "" {
		binary = "herdr"
	}
	done := run(append([]string{binary}, args...), s.env, "", 30*time.Second)
	if done.Err != nil || done.TimedOut || done.Code != 0 {
		detail := done.Stderr
		if detail == "" {
			detail = done.Stdout
		}
		stopf("herdr %s exited %d: %s", strings.Join(args, " "), done.Code, truncate(detail, 200))
	}
	return done.Stdout
}

func decodeObject(text, what string) map[string]any {
	var value map[string]any
	if strings.TrimSpace(text) == "" {
		return map[string]any{}
	}
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		stopf("%s printed no JSON", what)
	}
	return value
}

func object(value any) map[string]any { out, _ := value.(map[string]any); return out }

func list(value any) []any { out, _ := value.([]any); return out }

func text(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	}
	data, _ := json.Marshal(value)
	return string(data)
}

// rpc is one request on the Herdr socket; its result.
func (s *providerSmoke) rpc(path, method string, params map[string]any) map[string]any {
	connection, err := net.DialTimeout("unix", path, 10*time.Second)
	if err != nil {
		stopf("socket method %s failed: %v", method, err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	request, _ := json.Marshal(map[string]any{"id": "check", "method": method, "params": params})
	if _, err := connection.Write(append(request, '\n')); err != nil {
		stopf("socket method %s failed: %v", method, err)
	}
	line, _ := bufio.NewReaderSize(connection, 65536).ReadString('\n')
	response := map[string]any{}
	if strings.TrimSpace(line) != "" {
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			stopf("socket method %s failed: %v", method, err)
		}
	}
	result, ok := response["result"]
	if !ok {
		stopf("socket method %s failed: %s", method, text(response["error"]))
	}
	return object(result)
}

// subscribe opens (and closes) one subscription with every event the helpers use.
func (s *providerSmoke) subscribe(path, pane string) {
	var subscriptions []any
	for _, name := range HerdrSubscriptions {
		item := map[string]any{"type": name}
		switch name {
		case "pane.agent_status_changed":
			item["pane_id"] = pane
		case "pane.output_matched":
			item["pane_id"], item["source"] = pane, "recent"
			item["match"] = map[string]any{"type": "regex", "value": "check_provider_smoke-never-printed"}
		}
		subscriptions = append(subscriptions, item)
	}
	answer := s.rpc(path, "events.subscribe", map[string]any{"subscriptions": subscriptions})
	if answer["type"] != "subscription_started" {
		stopf("events.subscribe answered %s", text(answer))
	}
}

func (s *providerSmoke) checkInstalled(home string) string {
	if muxComponentAbsent(home) {
		return "installed helpers skipped: the install record (.local/state/loomatic/installed.json) lists no mux " +
			"component"
	}
	binary := filepath.Join(home, loomuxBinary)
	if info, err := os.Lstat(binary); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		stopf("%s is missing or not an executable file: install the mux component (%s)", binary, herdrSync)
	}
	var names []string
	for _, link := range herdrLinks {
		path := filepath.Join(home, link)
		if target, err := os.Readlink(path); err != nil || target != filepath.Base(binary) {
			stopf("%s is not a link to %s: install the herdr component (%s)", path, filepath.Base(binary), herdrSync)
		}
		names = append(names, filepath.Base(link))
	}
	return fmt.Sprintf("installed helpers: %s and its links %s", binary, strings.Join(names, ", "))
}

func (s *providerSmoke) checkConfig(home string, warnings *[]string) string {
	config := filepath.Join(home, herdrConfig)
	if info, err := os.Stat(config); err != nil || !info.Mode().IsRegular() {
		return "config.toml not managed here"
	}
	installed, _ := os.ReadFile(config)
	source, _ := os.ReadFile(filepath.Join(s.deps.Root, herdrConfigSrc))
	if string(installed) != string(source) {
		*warnings = append(*warnings, fmt.Sprintf("%s differs from %s; sync it (%s)", config, herdrConfigSrc, herdrSync))
	}
	binary := s.deps.which("herdr")
	done := run([]string{binary, "config", "check"}, s.env, "", 30*time.Second)
	if done.Err != nil || done.TimedOut || done.Code != 0 {
		output := spaces.ReplaceAllString(strings.TrimSpace(done.Stdout+done.Stderr), " ")
		stopf("herdr config check %s failed (exit %d): %s", config, done.Code, truncate(output, 300))
	}
	return "herdr config check"
}

// herdrCLI: the installed herdr is the pinned one and its --help keeps every command, flag, usage and value the
// helpers pass (offline); the pin.
func (s *providerSmoke) herdrCLI() string {
	if s.deps.which("herdr") == "" {
		stopf("herdr is not on PATH; install the herdr component first (installer/sync install --yes --components herdr)")
	}
	pinned, err := misePin(s.deps.Root, "github:herdrdev/herdr")
	if err != nil {
		stopf("installer/mise.toml: %v", err)
	}
	if version := strings.TrimSpace(s.herdr("--version")); version != "herdr "+pinned {
		stopf("installed '%s' differs from the pinned herdr %s; update the pin and this check together", version, pinned)
	}
	for _, entry := range HerdrCLI {
		help := s.herdr(append(slices.Clone(entry.Command), "--help")...)
		var missing []string
		for _, flag := range entry.Flags {
			if !strings.Contains(help, flag) {
				missing = append(missing, flag)
			}
		}
		name := strings.Join(entry.Command, " ")
		if len(missing) > 0 {
			stopf("herdr %s lost %s", name, strings.Join(missing, ", "))
		}
		if usage, ok := HerdrUsage[name]; ok && !strings.Contains(help, usage) {
			stopf("herdr %s no longer takes its arguments as the Herdr provider passes them ('%s' is not in its --help)",
				name, usage)
		}
	}
	for _, entry := range HerdrValues {
		help := s.herdr(entry.Group, entry.Verb, "--help")
		section := help
		if index := strings.Index(help, entry.Flag); index >= 0 {
			section = help[index:]
		}
		end := len(section)
		if possible := strings.Index(section, "possible values"); possible >= 0 {
			if blank := strings.Index(section[possible:], "\n\n"); blank >= 0 {
				end = possible + blank
			}
		} else if blank := strings.Index(section, "\n\n"); blank >= 0 {
			end = blank
		}
		var missing []string
		for _, value := range entry.Values {
			if !strings.Contains(section[:end], value) {
				missing = append(missing, value)
			}
		}
		if len(missing) > 0 {
			stopf("herdr %s %s %s no longer accepts %s", entry.Group, entry.Verb, entry.Flag, strings.Join(missing, ", "))
		}
	}
	return pinned
}

func (s *providerSmoke) home() string { return s.deps.home() }

// herdrOffline is the offline Herdr checks; (what was checked, the warnings).
func (s *providerSmoke) herdrOffline() ([]string, []string) {
	pinned := s.herdrCLI()
	var warnings []string
	home := s.home()
	return []string{"herdr " + pinned + ": CLI help", s.checkConfig(home, &warnings), s.checkInstalled(home)}, warnings
}

// herdrSmoke is the offline checks and the running server's.
func (s *providerSmoke) herdrSmoke() ([]string, []string) {
	pinned := s.herdrCLI()
	checked := []string{"CLI help"}
	inside := s.getenv("HERDR_ENV") == "1"
	socket := s.getenv("HERDR_SOCKET_PATH")
	server := inside
	if !inside {
		status := decodeObject(s.herdr("status", "server", "--json"), "herdr status server --json")
		switch {
		case status["running"] != true:
			where := text(status["socket"])
			if where == "" {
				where = "its socket"
			}
			checked = append(checked, "outside Herdr, no Herdr server running at "+where+": JSON and socket skipped "+
				"(the expected state on a Rex-only machine; start Herdr to check them)")
		case status["compatible"] == false || status["endpoint_compatible"] == false:
			stopf("the running Herdr server (%s) is not compatible with herdr %s: restart it when none of its panes is "+
				"needed (herdr server stop), then run this check again", text(status["version"]), pinned)
		default:
			if socket == "" {
				socket = text(status["socket"])
			}
			server = true
			checked = append(checked, "outside Herdr, through the running server ("+text(status["version"])+")")
		}
	}
	if server {
		panes := list(object(object(decodeObject(s.herdr("pane", "list"), "herdr pane list")["result"]))["panes"])
		tabs := list(object(object(decodeObject(s.herdr("tab", "list"), "herdr tab list")["result"]))["tabs"])
		var current map[string]any
		switch {
		case inside:
			current = object(object(decodeObject(s.herdr("pane", "current", "--current"), "herdr pane current")["result"])["pane"])
		case len(panes) > 0:
			current = object(panes[0])
		default:
			stopf("herdr pane list is empty on the running server: no pane for the read-only calls")
		}
		var unset []string
		for _, table := range []struct {
			name   string
			rows   []any
			fields []string
		}{{"pane list", panes, []string{"pane_id", "tab_id", "workspace_id", "label", "agent_session", "cwd",
			"foreground_cwd"}}, {"tab list", tabs, []string{"tab_id", "label"}}} {
			var lost []string
			for _, field := range table.fields {
				found := false
				for _, row := range table.rows {
					if _, ok := object(row)[field]; ok {
						found = true
					}
				}
				if !found {
					lost = append(lost, field)
				}
			}
			if !inside {
				var kept []string
				for _, field := range lost {
					if slices.Contains(optionalField, field) {
						unset = append(unset, table.name+" "+field)
					} else {
						kept = append(kept, field)
					}
				}
				lost = kept
			}
			if len(table.rows) == 0 || len(lost) > 0 {
				stopf("herdr %s JSON lost one of %s", table.name, strings.Join(table.fields, ", "))
			}
		}
		if len(unset) > 0 {
			checked = append(checked, strings.Join(unset, ", ")+" not checked (no row has one)")
		}
		if socket != "" {
			s.subscribe(socket, text(current["pane_id"]))
			checked = append(checked, "events.subscribe "+strings.Join(HerdrSubscriptions, ", "))
		}
		checked = append(checked, "read-only JSON")
		var plugins []any
		raw := strings.TrimSpace(s.herdr("plugin", "list", "--json"))
		var decoded any
		if raw == "" {
			decoded = []any{}
		} else if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			stopf("herdr plugin list --json printed no JSON")
		}
		if table, ok := decoded.(map[string]any); ok {
			if result, ok := table["result"].(map[string]any); ok {
				if found, ok := result["plugins"]; ok {
					plugins = list(found)
				}
			}
		} else {
			plugins = list(decoded)
		}
		for _, id := range herdrPlugins {
			name := strings.TrimPrefix(id, "loomatic.")
			var found map[string]any
			for _, plugin := range plugins {
				if row := object(plugin); row != nil && row["plugin_id"] == id {
					found = row
					break
				}
			}
			switch {
			case found == nil:
				checked = append(checked, name+" plugin not linked")
			case len(list(found["warnings"])) > 0 || found["enabled"] == false:
				reason := "disabled"
				if len(list(found["warnings"])) > 0 {
					reason = text(found["warnings"])
				}
				stopf("%s plugin: %s", name, reason)
			default:
				checked = append(checked, name+" plugin linked without warnings")
			}
		}
		checked = append(checked, s.primitives("herdr", text(current["workspace_id"]), text(current["pane_id"])))
	}
	var warnings []string
	home := s.home()
	checked = append(checked, s.checkConfig(home, &warnings), s.checkInstalled(home))
	return append([]string{"herdr " + pinned + ": " + checked[0]}, checked[1:]...), warnings
}

// BuildCheckoutLoomux builds root's tools/loomux/cmd/loomux into directory with the real user's pinned Go and module
// cache, read-only and offline, with a build cache of its own beside the binary; an error naming the explicit install
// that puts them there.
func BuildCheckoutLoomux(root, directory string, environ []string) (string, error) {
	lookup := func(name string) string {
		for index := len(environ) - 1; index >= 0; index-- {
			if value, ok := strings.CutPrefix(environ[index], name+"="); ok {
				return value
			}
		}
		return ""
	}
	home := lookup("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	data, err := os.ReadFile(filepath.Join(root, "installer/mise.toml"))
	match := regexp.MustCompile(`(?m)^go = "([^"]+)"$`).FindSubmatch(data)
	if err != nil || match == nil {
		return "", errors.New("installer/mise.toml pins no go")
	}
	mise := lookup("MISE_DATA_DIR")
	if mise == "" {
		base := lookup("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(home, ".local/share")
		}
		mise = filepath.Join(base, "mise")
	}
	goBinary := filepath.Join(mise, "installs/go", string(match[1]), "bin/go")
	if info, err := os.Stat(goBinary); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("the pinned Go %s is not at %s: run %s from the checkout once", match[1], goBinary,
			LoomuxInstall)
	}
	cache := lookup("GOMODCACHE")
	if cache == "" {
		if gopath := strings.Split(lookup("GOPATH"), string(os.PathListSeparator))[0]; gopath != "" {
			cache = filepath.Join(gopath, "pkg/mod")
		} else {
			cache = filepath.Join(home, "go/pkg/mod")
		}
	}
	if info, err := os.Stat(cache); err != nil || !filepath.IsAbs(cache) || !info.IsDir() {
		return "", fmt.Errorf("no Go module cache at %s: run %s from the checkout once", cache, LoomuxInstall)
	}
	var env []string
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "GO") && !strings.HasPrefix(entry, "CGO_") {
			env = append(env, entry)
		}
	}
	env = append(env, "GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly", "GOWORK=off", "CGO_ENABLED=0", "GOENV=off",
		"GOPROXY=off", "GOMODCACHE="+cache, "GOCACHE="+filepath.Join(directory, "go-cache"))
	binary := filepath.Join(directory, "loomux")
	done := run([]string{goBinary, "build", "-trimpath", "-buildvcs=false", "-o", binary, "./tools/loomux/cmd/loomux"},
		env, root, 600*time.Second)
	if info, err := os.Stat(binary); done.Err != nil || done.TimedOut || done.Code != 0 || err != nil || !info.Mode().IsRegular() {
		detail := strings.TrimSpace(done.Stderr)
		if len(detail) > 600 {
			detail = detail[len(detail)-600:]
		}
		return "", fmt.Errorf("loomux did not build from the checkout offline (a module go.sum pins missing from %s?): "+
			"run %s from the checkout once\n%s", cache, LoomuxInstall, detail)
	}
	return binary, nil
}

// checkoutLoomux is this checkout's loomux, built once per run in a scratch directory (GivenLoomux: a prebuilt one).
func (s *providerSmoke) checkoutLoomux() string {
	if given := s.getenv(GivenLoomux); given != "" {
		return given
	}
	if len(s.built) == 0 {
		directory, err := os.MkdirTemp("", "provider-smoke-bin-")
		if err != nil {
			stopf("%v", err)
		}
		s.built = append(s.built, directory)
		if _, err := BuildCheckoutLoomux(s.deps.Root, directory, s.env); err != nil {
			stopf("%v", err)
		}
	}
	return filepath.Join(s.built[0], "loomux")
}

// primitives is the provider's read-only primitives on the live server, in this checkout's loomux.
func (s *providerSmoke) primitives(name, workspace, own string) string {
	argv := []string{s.checkoutLoomux(), "--as=provider-smoke", name}
	if workspace != "" {
		argv = append(argv, workspace)
		if own != "" {
			argv = append(argv, own)
		}
	}
	done := run(argv, s.env, "", 180*time.Second)
	if done.Err != nil || done.TimedOut {
		stopf("loomux --as=provider-smoke %s: %v", name, done.Err)
	}
	if done.Code != 0 {
		detail := strings.TrimSpace(done.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(done.Stdout)
		}
		if detail == "" {
			stopf("loomux --as=provider-smoke exited %d", done.Code)
		}
		stopf("%s", truncate(detail, 400))
	}
	return strings.TrimSpace(done.Stdout)
}

func (s *providerSmoke) rexWhoami(binary string) result {
	return run([]string{binary, "--autostart=false", "--timeout=5s", "whoami", "--json"}, s.env, "", 15*time.Second)
}

func (s *providerSmoke) rexSmoke() ([]string, []string) {
	binary := s.deps.which("rex")
	if binary == "" {
		stopf("rex is not on PATH; install the rex component first")
	}
	whoami := s.rexWhoami(binary)
	if whoami.Err != nil || whoami.TimedOut {
		stopf("rex whoami: %v", whoami.Err)
	}
	if whoami.Code != 0 {
		first := "no answer"
		if lines := strings.Split(strings.TrimSpace(whoami.Stderr), "\n"); lines[0] != "" {
			first = truncate(lines[0], 120)
		}
		return []string{"rex: no Rex server reachable (" + first + "): primitives skipped (it never starts one)"}, nil
	}
	session := text(decodeObject(whoami.Stdout, "rex whoami --json")["session_id"])
	block := s.getenv("REX_BLOCK")
	if block == "" {
		session = ""
	}
	return []string{"rex: " + s.primitives("rex", session, block)}, nil
}

// ProviderWriteTerminalReason is why NAME's --write smoke cannot use this terminal ("" when it can): HERDR_PANE_ID
// for Herdr, REX_BLOCK for Rex, a Herdr pane taking precedence over an inherited Rex block.
func ProviderWriteTerminalReason(name string, getenv func(string) string) string {
	herdr := getenv("HERDR_PANE_ID") != ""
	if name == "herdr" {
		if herdr {
			return ""
		}
		return "not in a Herdr pane (HERDR_PANE_ID is unset)"
	}
	if herdr {
		return "not in a Rex terminal (the current Herdr pane owns it)"
	}
	if getenv("REX_BLOCK") != "" {
		return ""
	}
	return "not in a Rex terminal (REX_BLOCK is unset)"
}

// writeSmoke runs loomux-job and loomux-service of this checkout's loomux on provider name, in a scratch state
// directory; on any failure its own job and service are stopped and cleaned before it fails.
func (s *providerSmoke) writeSmoke(name string) string {
	workspace := ""
	if name == "herdr" && s.getenv("HERDR_PANE_ID") != "" {
		current := decodeObject(s.herdr("pane", "current", "--current"), "herdr pane current")
		workspace = text(object(object(current["result"])["pane"])["workspace_id"])
		if workspace == "" {
			stopf("--write runs in a Herdr pane: herdr pane current named no workspace")
		}
	} else if name == "rex" && s.getenv("REX_BLOCK") != "" {
		if binary := s.deps.which("rex"); binary != "" {
			if whoami := s.rexWhoami(binary); whoami.Err == nil && !whoami.TimedOut {
				var value map[string]any
				if json.Unmarshal([]byte(whoami.Stdout), &value) == nil {
					workspace = text(value["session_id"])
				}
			}
		}
	}
	if workspace == "" {
		reason := ProviderWriteTerminalReason(name, s.getenv)
		if reason == "" {
			reason = "no workspace"
		}
		stopf("--write runs in a %s terminal: %s", strings.ToUpper(name[:1])+name[1:], reason)
	}
	binary := s.checkoutLoomux()
	tools := filepath.Dir(binary)
	// The two commands the smoke runs; each runs its backend's entry in its own process (#334: no herdr-* beside it).
	for _, link := range []string{"loomux-job", "loomux-service"} {
		path := filepath.Join(tools, link)
		if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
			if err := os.Symlink(filepath.Base(binary), path); err != nil {
				stopf("%v", err)
			}
		}
	}
	scratch, err := os.MkdirTemp("", "provider-smoke-")
	if err != nil {
		stopf("%v", err)
	}
	defer os.RemoveAll(scratch)
	env := append(slices.Clone(s.env), "LOOMUX_BACKEND="+name, "XDG_STATE_HOME="+scratch, "LOOMUX_JOB_AUTO_PRUNE=0")
	tag := "smoke-" + strconv.Itoa(os.Getpid())
	var opened []string
	call := func(timeout time.Duration, args ...string) result {
		return run(append([]string{filepath.Join(tools, args[0])}, args[1:]...), env, scratch, timeout)
	}
	tool := func(timeout time.Duration, args ...string) string {
		done := call(timeout, args...)
		if done.TimedOut {
			stopf("%s timed out after %g s", strings.Join(args, " "), timeout.Seconds())
		}
		if done.Err != nil || done.Code != 0 {
			detail := strings.TrimSpace(done.Stderr)
			if detail == "" {
				detail = strings.TrimSpace(done.Stdout)
			}
			stopf("%s exited %d: %s", strings.Join(args, " "), done.Code, truncate(detail, 300))
		}
		return done.Stdout
	}
	defer func() {
		for index := len(opened) - 1; index >= 0; index-- { // best effort: the failure being reported is what matters
			steps := [][]string{{"loomux-service", "stop", tag}}
			if opened[index] == "job" {
				steps = [][]string{{"loomux-job", "stop", tag}, {"loomux-job", "clean", tag}}
			}
			for _, step := range steps {
				call(120*time.Second, step...)
			}
		}
	}()
	opened = append(opened, "job")
	tool(120*time.Second, "loomux-job", "run", tag, "--workspace", workspace, "--", "sh", "-c", "echo "+tag+"-job")
	waited := tool(180*time.Second, "loomux-job", "wait", tag, "--foreground", "--timeout-min", "2")
	if !strings.Contains(waited, "RESULT: done") || !strings.Contains(waited, tag+"-job") {
		tail := strings.TrimSpace(waited)
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}
		stopf("loomux-job wait %s: %s", tag, tail)
	}
	status := decodeObject(tool(120*time.Second, "loomux-job", "status", tag, "--json"), "loomux-job status")
	jobs := list(status["jobs"])
	if len(jobs) == 0 || object(jobs[0])["state"] != "done" {
		state := "no job"
		if len(jobs) > 0 {
			state = text(object(jobs[0])["state"])
		}
		stopf("loomux-job status %s: %s", tag, state)
	}
	tool(120*time.Second, "loomux-job", "clean", tag)
	opened = opened[:len(opened)-1]
	// The marker is printed from two words: the typed command line (in Herdr's recent output too) never holds it.
	opened = append(opened, "service")
	tool(120*time.Second, "loomux-service", "start", tag, "--cwd", scratch, "--ready", tag+"-up", "--timeout-s", "60",
		"--workspace", workspace, "--", "sh", "-c", "printf '%s-up\\n' "+tag+"; exec sleep 600")
	if listed := tool(120*time.Second, "loomux-service", "list"); !strings.Contains(listed, tag) {
		stopf("loomux-service list does not show %s: %s", tag, truncate(strings.TrimSpace(listed), 300))
	}
	tool(120*time.Second, "loomux-service", "stop", tag)
	opened = opened[:len(opened)-1]
	return name + ": loomux-job run, wait, status, clean and loomux-service start, list, stop in a scratch state " +
		"directory"
}

func (s *providerSmoke) cleanup() {
	for _, directory := range s.built {
		_ = os.RemoveAll(directory)
	}
}

// guarded runs body, turning a providerStop into its message on stderr (prefix) and exit 1.
func guarded(deps Deps, prefix string, body func() int) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			stop, ok := recovered.(providerStop)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintln(deps.Stderr, prefix+stop.message)
			code = 1
		}
	}()
	return body()
}

func reportChecks(deps Deps, prefix string, checked, warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintln(deps.Stderr, prefix+"warning: "+warning)
	}
	line := prefix + strings.Join(checked, "; ") + " passed"
	if len(warnings) > 0 {
		plural := "s"
		if len(warnings) == 1 {
			plural = ""
		}
		line += fmt.Sprintf(" with %d warning%s", len(warnings), plural)
	}
	fmt.Fprintln(deps.Stdout, line)
}

// ProviderSmoke is `check check_provider_smoke.py --provider herdr|rex [--write]`.
func ProviderSmoke(argv []string, deps Deps) int {
	var args struct {
		Provider string
		Write    bool
	}
	parser := cli.New("check_provider_smoke.py", "The live smoke of each loomux provider (Rex, Herdr) against the "+
		"real multiplexer (#211).")
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	parser.String(&args.Provider, "", "--provider").Choices("herdr", "rex").Required()
	parser.Flag(&args.Write, "also run loomux-job and loomux-service (opens and closes them)", "--write")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	s := &providerSmoke{deps: deps, env: deps.environ()}
	defer s.cleanup()
	return guarded(deps, providerPrefix, func() int {
		var checked, warnings []string
		if args.Provider == "herdr" {
			checked, warnings = s.herdrSmoke()
		} else {
			checked, warnings = s.rexSmoke()
		}
		if args.Write {
			if reason := ProviderWriteTerminalReason(args.Provider, s.getenv); reason != "" {
				stopf("--write runs in a %s terminal: %s", strings.ToUpper(args.Provider[:1])+args.Provider[1:], reason)
			}
			checked = append(checked, providerWrite(s, args.Provider))
		}
		reportChecks(deps, providerPrefix, checked, warnings)
		return 0
	})
}

// providerWrite is the --write smoke (a variable: the tests' stand-in for the guard tests).
var providerWrite = func(s *providerSmoke, name string) string { return s.writeSmoke(name) }

// HerdrRuntime is `check check_herdr_runtime.py`: the offline Herdr checks; no server is contacted.
func HerdrRuntime(_ []string, deps Deps) int {
	s := &providerSmoke{deps: deps, env: deps.environ()}
	return guarded(deps, "[check_herdr_runtime] ", func() int {
		checked, warnings := s.herdrOffline()
		reportChecks(deps, "[check_herdr_runtime] ", checked, warnings)
		return 0
	})
}
