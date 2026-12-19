package dispatch

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Deps are the launcher's tools and its outside world.
type Deps struct {
	Stdout, Stderr io.Writer
	Env            shared.Env // nil: the process's
	Here           string     // the launcher's directory (the Herdr tools beside it)
	// Lane runs the lane engine with the backend for new lanes ("" for none chosen).
	Lane func(argv []string, backend string) int
	// Heavy runs lane-heavy; Notify runs `loomux notify`.
	Heavy  func(argv []string) int
	Notify func(argv []string) int
	// RexJob and RexService run the tool on the Rex backend in this process.
	RexJob     func(argv []string) int
	RexService func(argv []string) int
	// Exec replaces this process (nil: syscall.Exec).
	Exec func(path string, argv, env []string) error
	// ListHosts lists one backend's saved machines (nil: its provider's).
	ListHosts func(backend string, env shared.Env, timeout float64) shared.HostListing
}

// tools are the neutral tools a backend runs and the Herdr command each runs on the Herdr backend ("": a recorded
// parity gap, exit 69 on Herdr).
var tools = map[string]string{"loomux-service": "herdr-service", "loomux-job": "herdr-job"}

// recordDirs are where each backend keeps a tool's records under the state home.
var recordDirs = map[string]map[string][]string{
	"loomux-job":     {"rex": {"loomux-job", "rex"}, "herdr": {"loomux-job", "herdr"}},
	"loomux-service": {"rex": {"loomux-service", "rex"}, "herdr": {"herdr-service"}},
}

var recordName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,27}$`)

type recordCommand struct {
	valued  map[string]bool
	listing bool
}

func set(values ...string) map[string]bool {
	out := map[string]bool{}
	for _, value := range values {
		out[value] = true
	}
	return out
}

// recordCommands are, per tool and subcommand, the options that take a value and whether the subcommand without names
// lists every record.
var recordCommands = map[string]map[string]recordCommand{
	"loomux-job": {"wait": {set("--timeout-min", "--thread"), false}, "log": {set("--lines"), false},
		"stop": {set(), false}, "status": {set(), true}, "clean": {set(), true}, "prune": {set(), true}},
	"loomux-service": {"stop": {set("--machine"), false}, "restart": {set("--workspace", "--session", "--machine"), false},
		"list": {set("--machine"), true}},
}

// recordNames are the record names a subcommand's arguments give, and the options seen; ok false when they cannot be
// read without the backend's own parser (a value missing, `--`).
func recordNames(argv []string, valued map[string]bool) ([]string, map[string]bool, bool) {
	var names []string
	options := map[string]bool{}
	for index := 0; index < len(argv); index++ {
		item := argv[index]
		if item == "--" {
			return nil, nil, false
		}
		if strings.HasPrefix(item, "-") {
			option, _, _ := strings.Cut(item, "=")
			options[option] = true
			if valued[option] && !strings.Contains(item, "=") {
				index++
				if index >= len(argv) {
					return nil, nil, false
				}
			}
		} else {
			names = append(names, item)
		}
	}
	return names, options, true
}

func stateHome(env shared.Env) string {
	if state := env.Get("XDG_STATE_HOME"); state != "" {
		return state
	}
	home := env.Get("HOME")
	if home == "" {
		home = shared.Home()
	}
	return filepath.Join(home, ".local/state")
}

// recordsIn is the first of dirs holding a record ("" for none): a backend's record directories, the loomux one and
// the former one read beside it (#310).
func recordsIn(dirs []string) string {
	for _, place := range dirs {
		matches, _ := filepath.Glob(filepath.Join(shared.GlobEscape(place), "*.json"))
		for _, path := range matches {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return place
			}
		}
	}
	return ""
}

// recordIn is the record directory of dirs holding name's record ("" for none), the loomux one first.
func recordIn(dirs []string, name string) string {
	for _, place := range dirs {
		if info, err := os.Stat(filepath.Join(place, name+".json")); err == nil && info.Mode().IsRegular() {
			return place
		}
	}
	return ""
}

// recordBackend is, with no backend chosen, the backend a command keyed by records runs on, from where its records
// are; nil for a listing with no record under either backend.
func recordBackend(tool string, argv []string, env shared.Env) (*Selection, error) {
	sub := -1
	for index, item := range argv {
		if !strings.HasPrefix(item, "-") {
			sub = index
			break
		}
	}
	var spec recordCommand
	found := false
	if sub >= 0 {
		spec, found = recordCommands[tool][argv[sub]]
	}
	var names []string
	var options map[string]bool
	parsed := false
	if found {
		names, options, parsed = recordNames(argv[sub+1:], spec.valued)
	}
	if !found || !parsed || sub != 0 || options["--machine"] {
		return nil, fail(ExUsage, "%s", NoChoice(env))
	}
	state := stateHome(env)
	places := map[string][]string{}
	for backend, parts := range recordDirs[tool] {
		places[backend] = shared.StateDirs(state, parts...)
	}
	if len(names) == 0 {
		if !spec.listing {
			return nil, fail(ExUsage, "%s", NoChoice(env))
		}
		var holding, dirs []string
		for _, backend := range Backends {
			if place := recordsIn(places[backend]); place != "" {
				holding = append(holding, backend)
				dirs = append(dirs, place)
			}
		}
		switch len(holding) {
		case 0:
			return nil, nil
		case 1:
			return &Selection{holding[0], fmt.Sprintf("its records (%s)", dirs[0])}, nil
		}
		return nil, fail(ExUsage, "records under both %s (%s) and %s", strings.Join(holding, " and "),
			strings.Join(dirs, ", "), NoChoice(env))
	}
	var chosen []string
	var split []string
	first := ""
	for _, name := range names {
		var backends []string
		for _, backend := range Backends {
			if place := recordIn(places[backend], name); recordName.MatchString(name) && place != "" {
				backends = append(backends, backend)
				if first == "" {
					first = place
				}
			}
		}
		if len(backends) != 1 {
			where := "both rex and herdr"
			if len(backends) == 0 {
				where = "neither backend"
			}
			return nil, fail(ExUsage, "%s is recorded under %s, and %s", name, where, NoChoice(env))
		}
		split = append(split, fmt.Sprintf("%s: %s", name, backends[0]))
		if len(chosen) == 0 || chosen[0] != backends[0] {
			chosen = append(chosen, backends[0])
		}
	}
	if len(chosen) > 1 {
		return nil, fail(ExUsage, "the records are on different backends (%s): name one backend's at a time, or %s",
			strings.Join(split, ", "), NoChoice(env))
	}
	return &Selection{chosen[0], fmt.Sprintf("the record of %s (%s)", strings.Join(names, ", "), first)}, nil
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

// emptyListing is a listing with no record under either backend and none chosen: the empty answer, the hint on
// stderr.
func (d Deps) emptyListing(tool string, argv []string, env shared.Env) int {
	if tool == "loomux-job" && contains(argv, "status") && contains(argv, "--json") {
		fmt.Fprintln(d.Stdout, "{\n  \"jobs\": []\n}")
	}
	fmt.Fprintf(d.Stderr, "%s: nothing recorded here; %s\n", tool, NoChoice(env))
	return 0
}

func (d Deps) helpWithoutChoice(tool string, env shared.Env) int {
	fmt.Fprintf(d.Stdout, "usage: %s ... (%s)\n\nEach backend's help: LOOMUX_BACKEND=rex %s --help, LOOMUX_BACKEND=herdr %s "+
		"--help. Without a choice, the commands on existing records still run on their records' backend (docs/loomux.md, "+
		"Backend choice).\n", tool, NoChoice(env), tool, tool)
	return 0
}

// herdrTool is the Herdr command next to this launcher, else on PATH. Only an absolute launcher directory has
// siblings: an empty or relative one would look in the working directory.
func (d Deps) herdrTool(name string, env shared.Env) (string, error) {
	if filepath.IsAbs(d.Here) {
		sibling := filepath.Join(d.Here, name)
		if info, err := os.Stat(sibling); err == nil && info.Mode().IsRegular() && unixExecutable(sibling) {
			return sibling, nil
		}
	}
	path := env.Get("PATH")
	if _, ok := env.Lookup("PATH"); !ok {
		path = shared.DefaultPath
	}
	if found := shared.LookPathIn(name, path); found != "" {
		return found, nil
	}
	return "", fail(127, "%s not found: sync the herdr component (Loomatic bootstrap) or choose LOOMUX_BACKEND=rex", name)
}

func unixExecutable(path string) bool { return syscall.Access(path, 1) == nil }

// Main runs tool (lane, lane-heavy, loomux-job, loomux-service or mux) with argv: the exit status.
func Main(tool string, argv []string, d Deps) int {
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	env := d.Env
	if env == nil {
		env = shared.ProcessEnv()
	}
	code, err := d.route(tool, argv, env)
	if err != nil {
		status := 1
		if failure, ok := err.(*Error); ok {
			status = failure.Status
		}
		fmt.Fprintf(d.Stderr, "%s: %s\n", tool, err.Error())
		return status
	}
	return code
}

func (d Deps) route(tool string, argv []string, env shared.Env) (int, error) {
	switch tool {
	case "loomux":
		return d.muxCommand(argv, env)
	case "lane":
		chosen, err := SelectBackend(env)
		if err != nil {
			return 0, err
		}
		backend := ""
		if chosen != nil {
			backend = chosen.Backend
		}
		return d.Lane(argv, backend), nil
	case "lane-heavy":
		return d.Heavy(argv), nil
	}
	herdr, known := tools[tool]
	if !known {
		return 0, fail(2, "unknown launcher name %s (expected one of loomux, lane, loomux-service, loomux-job, lane-heavy)",
			pyjson.Quote(tool))
	}
	selection, err := SelectBackend(env)
	if err != nil {
		return 0, err
	}
	if selection == nil {
		if len(argv) > 0 && (argv[0] == "-h" || argv[0] == "--help") {
			return d.helpWithoutChoice(tool, env), nil
		}
		if selection, err = recordBackend(tool, argv, env); err != nil {
			return 0, err
		}
		if selection == nil {
			return d.emptyListing(tool, argv, env), nil
		}
	}
	if selection.Backend == "herdr" && herdr == "" {
		return 0, fail(shared.ExUnavailable, "%s has no Herdr backend (Rex only; backend herdr: %s): run it in a Rex "+
			"terminal or with LOOMUX_BACKEND=rex, or use herdr-service or a Herdr pane instead", tool, selection.Reason)
	}
	if selection.Backend == "herdr" {
		path, err := d.herdrTool(herdr, env)
		if err != nil {
			return 0, err
		}
		run := d.Exec
		if run == nil {
			run = syscall.Exec
		}
		if err := run(path, append([]string{herdr}, argv...), env.Entries()); err != nil {
			return 0, fail(126, "%s", shared.OSErrorText(&os.PathError{Op: "exec", Path: path, Err: err}))
		}
		return 0, nil
	}
	if tool == "loomux-job" {
		return d.RexJob(argv), nil
	}
	return d.RexService(argv), nil
}
