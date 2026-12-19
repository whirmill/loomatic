// Package rexappsettings applies the managed Rex.app settings through client actions (docs/rex.md), the port of
// tools/helpers/bin/rex-app-settings: the [mac] table of ~/.config/rex/app-settings.toml goes to every connected
// macOS app and the [ios] table to every iOS app, one `rex -C <client> do client.setting.<key>` per setting. Nothing is
// written on disk: the settings live in the app.
package rexappsettings

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

const doc = "rex-app-settings: apply the managed Rex.app settings through client actions (docs/rex.md).\n" +
	"\n" +
	"  rex-app-settings apply [--client ID] [--dry-run]\n" +
	"  rex-app-settings show\n" +
	"\n" +
	"Rex.app keeps its settings (font, theme, notifications...) in the app, not in init.lua. Each\n" +
	"`client.setting.<key>` action sets one of them. This applies the [mac] table of\n" +
	"~/.config/rex/app-settings.toml (REX_APP_SETTINGS overrides the path) to every connected macOS app\n" +
	"and the [ios] table to every iOS app, or only to the app whose client ID ends with --client. The app\n" +
	"must be open with Remote Control on (Settings > General); it says so when it is off, and this stops\n" +
	"for that app. Nothing runs during bootstrap.\n"

// sections map a Rex app's platform to its table, in the order show prints them.
var sections = []struct{ platform, table string }{{"macos", "mac"}, {"ios", "ios"}}

// RexTimeout bounds each rex call.
const RexTimeout = 20 * time.Second

// Result is a finished rex call (subprocess.CompletedProcess).
type Result struct {
	Code           int
	Stdout, Stderr string
}

// Deps are the command's seams; the zero value is the real process.
type Deps struct {
	Environ        []string
	Stdout, Stderr io.Writer
	// Rex runs rex with args (the real one: the rex on PATH, bounded by RexTimeout); found is false when no rex is
	// on PATH.
	Rex func(args []string) (result Result, found bool)
}

func (d *Deps) fill() {
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Rex == nil {
		environ := d.Environ
		d.Rex = func(args []string) (Result, bool) { return runRex(environ, args) }
	}
}

// runRex runs the rex on PATH; a call that outlasts RexTimeout is killed and reads as exit 1 "rex ... timed out".
func runRex(environ []string, args []string) (Result, bool) {
	path := py.Which("rex", environ)
	if path == "" {
		return Result{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), RexTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, path, args...)
	command.Args[0] = "rex"
	command.Env = environ
	command.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() != nil {
		return Result{1, "", "rex " + strings.Join(args[:min(3, len(args))], " ") + " timed out\n"}, true
	}
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		py.Raise(fmt.Sprintf("%T", err), "%v", err)
	}
	return Result{code, stdout.String(), stderr.String()}, true
}

// exitError is the Python's sys.exit(message): the message on stderr, exit 1.
type exitError struct{ message string }

func (e *exitError) Error() string { return e.message }

func fail(format string, args ...any) error { return &exitError{fmt.Sprintf(format, args...)} }

// SettingsPath is REX_APP_SETTINGS, else $XDG_CONFIG_HOME (or ~/.config)/rex/app-settings.toml.
func SettingsPath(environ []string) string {
	if path, _ := py.Getenv(environ, "REX_APP_SETTINGS"); path != "" {
		return py.PurePath(path)
	}
	base, _ := py.Getenv(environ, "XDG_CONFIG_HOME")
	if base == "" {
		base = home(environ) + "/.config"
	}
	return py.PurePath(base + "/rex/app-settings.toml")
}

// home is Path.home(): HOME (without its trailing slashes; "/" when it is only slashes or empty), else the user
// database's.
func home(environ []string) string {
	if value, ok := py.Getenv(environ, "HOME"); ok {
		if trimmed := strings.TrimRight(value, "/"); trimmed != "" {
			return trimmed
		}
		return "/"
	}
	if current, err := user.Current(); err == nil {
		return current.HomeDir
	}
	return "/"
}

// Tables are the [mac] and [ios] tables, their keys in the file's order.
type Tables map[string]*jsonvalue.Object

// LoadSettings reads the settings file: each section a table of strings, numbers and booleans.
func LoadSettings(path string) (Tables, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fail("rex-app-settings: %s is missing: sync the rex component (Loomatic bootstrap)", path)
	}
	if err != nil {
		return nil, fail("rex-app-settings: cannot read %s: %s", path, py.OSError(err, path))
	}
	text, err := py.ReadText(data)
	if err != nil {
		return nil, fail("rex-app-settings: cannot read %s: %v", path, err)
	}
	var document map[string]any
	meta, err := toml.Decode(text, &document)
	if err != nil {
		return nil, fail("rex-app-settings: cannot read %s: %v", path, err)
	}
	tables := Tables{}
	for _, section := range sections {
		raw, present := document[section.table]
		table := jsonvalue.NewObject()
		if present {
			values, isTable := raw.(map[string]any)
			if !isTable {
				return nil, fail("rex-app-settings: %s: [%s] must be a table", path, section.table)
			}
			for _, key := range meta.Keys() {
				if len(key) != 2 || key[0] != section.table || table.Has(key[1]) {
					continue
				}
				value := values[key[1]]
				switch value.(type) {
				case map[string]any, []any, []map[string]any:
					return nil, fail("rex-app-settings: %s: [%s] %s must be a string, number or boolean", path,
						section.table, key[1])
				}
				table.Set(key[1], value)
			}
		}
		tables[section.table] = table
	}
	return tables, nil
}

// dumps is json.dumps(value) of a setting (a date or time raises the Python's TypeError).
func dumps(value any, options jsonout.Options) string {
	check := func(item any) {
		if moment, ok := item.(time.Time); ok {
			kind := "datetime"
			switch moment.Location().String() { // BurntSushi/toml's zones of a local date and a local time
			case "date-local":
				kind = "date"
			case "time-local":
				kind = "time"
			}
			py.Raise("TypeError", "Object of type %s is not JSON serializable", kind)
		}
	}
	if object, ok := value.(*jsonvalue.Object); ok {
		for _, key := range object.Keys() {
			item, _ := object.Get(key)
			if table, isTable := item.(*jsonvalue.Object); isTable {
				for _, inner := range table.Keys() {
					found, _ := table.Get(inner)
					check(found)
				}
			}
			check(item)
		}
	}
	check(value)
	text, err := jsonvalue.Dumps(value, options)
	if err != nil {
		py.Raise("TypeError", "%v", err)
	}
	return text
}

type app struct{ id, platform string }

// apps are the connected Rex apps (client ID, platform), or the one whose ID ends with only.
func apps(deps Deps, only string, hasOnly bool) ([]app, error) {
	done, found := deps.Rex([]string{"client", "ls", "--json"})
	if !found {
		return nil, fail("rex-app-settings: rex is not on PATH: sync the rex component (Loomatic bootstrap)")
	}
	if done.Code != 0 {
		return nil, fail("rex-app-settings: rex client ls failed: %s", py.Strip(done.Stderr))
	}
	unexpected := fail("rex-app-settings: rex client ls --json printed something unexpected")
	decoded, err := jsonvalue.Decode([]byte(done.Stdout))
	if err != nil {
		return nil, unexpected
	}
	listing, isObject := decoded.(*jsonvalue.Object)
	if !isObject {
		return nil, unexpected
	}
	clients, _ := listing.Get("clients")
	if !listing.Has("clients") {
		clients = []any{}
	}
	var items []any
	switch value := clients.(type) {
	case []any:
		items = value
	case string, *jsonvalue.Object: // iterating a str or a dict yields its characters or keys: str has no .get
		if py.Truthy(value) {
			py.Raise("AttributeError", "'str' object has no attribute 'get'")
		}
	default:
		py.Raise("TypeError", "'%s' object is not iterable", py.TypeName(clients))
	}
	var targets []app
	for _, client := range items {
		info := py.Or(py.Get(client, "info"), jsonvalue.NewObject())
		id := py.GetOr(client, "client_id", "")
		kind := py.Get(info, "kind")
		if kind != "app" {
			continue
		}
		idText, isText := id.(string)
		if !isText {
			py.Raise("TypeError", "client_id %s is not a string", py.Repr(id))
		}
		if hasOnly && !strings.HasSuffix(idText, only) {
			continue
		}
		platform := py.Or(py.Get(info, "platform"), "")
		platformText, isText := platform.(string)
		if !isText {
			py.Raise("TypeError", "platform %s is not a string", py.Repr(platform))
		}
		targets = append(targets, app{idText, platformText})
	}
	return targets, nil
}

// apply sets each app's table; exit 3 without an app, 1 when a setting failed.
func apply(deps Deps, tables Tables, only string, hasOnly, dryRun bool) (int, error) {
	targets, err := apps(deps, only, hasOnly)
	if err != nil {
		return 0, err
	}
	if len(targets) == 0 {
		suffix := ""
		if hasOnly && only != "" {
			suffix = " with an ID ending in " + only
		}
		fmt.Fprintln(deps.Stderr, "rex-app-settings: no connected Rex app"+suffix+": open Rex.app first")
		return 3, nil
	}
	failed := false
	for _, target := range targets {
		table := jsonvalue.NewObject()
		for _, section := range sections {
			if section.platform == target.platform {
				table = tables[section.table]
			}
		}
		if table.Len() == 0 {
			platform := target.platform
			if platform == "" {
				platform = "unknown platform"
			}
			fmt.Fprintf(deps.Stdout, "%s (%s): nothing to apply\n", target.id, platform)
			continue
		}
		for _, key := range table.Keys() {
			value, _ := table.Get(key)
			if dryRun {
				fmt.Fprintf(deps.Stdout, "%s: would set %s = %s\n", target.id, key, dumps(value, jsonout.Options{}))
				continue
			}
			done, found := deps.Rex([]string{"-C", target.id, "do", "client.setting." + key, "--args",
				dumps(jsonvalue.NewObject("value", value), jsonout.Options{})})
			if !found {
				return 0, fail("rex-app-settings: rex is not on PATH: sync the rex component (Loomatic bootstrap)")
			}
			message := done.Stderr
			if message == "" {
				message = done.Stdout
			}
			message = py.Strip(message)
			// rex do can exit 0 with an error message when the app refuses.
			if done.Code != 0 || strings.HasPrefix(message, "Error:") {
				failed = true
				if message == "" {
					message = fmt.Sprintf("exit %d", done.Code)
				}
				fmt.Fprintf(deps.Stderr, "%s: %s: %s\n", target.id, key, message)
				if strings.Contains(message, "Remote Control") {
					break // every other setting would be refused the same way
				}
				continue
			}
			fmt.Fprintf(deps.Stdout, "%s: set %s = %s\n", target.id, key, dumps(value, jsonout.Options{}))
		}
	}
	if failed {
		return 1, nil
	}
	return 0, nil
}

// Main runs rex-app-settings with argv (without the program name).
func Main(argv []string, deps Deps) (code int) {
	deps.fill()
	defer func() {
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*py.Unexpected)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(deps.Stderr, "rex-app-settings: unexpected %s\n", unexpected)
			code = 1
		}
	}()
	parser := cli.New("rex-app-settings", strings.SplitN(doc, "\n\n", 2)[0])
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	var only string
	var dryRun bool
	applyCommand := parser.Command("apply", "set the managed settings in the connected Rex apps")
	client := applyCommand.String(&only, "only the app whose client ID ends with this", "--client")
	applyCommand.Flag(&dryRun, "print what would be set", "--dry-run")
	parser.Command("show", "print the managed settings")
	if status, ok := parser.Run(argv); !ok {
		return status
	}
	path := SettingsPath(deps.Environ)
	tables, err := LoadSettings(path)
	if err == nil && parser.Chosen().Name() == "show" {
		shown := jsonvalue.NewObject("path", path)
		for _, section := range sections {
			shown.Set(section.table, tables[section.table])
		}
		fmt.Fprintln(deps.Stdout, dumps(shown, jsonout.Options{Indent: 2}))
		return 0
	}
	if err == nil {
		code, err = apply(deps, tables, only, client.Given(), dryRun)
	}
	if err != nil {
		fmt.Fprintln(deps.Stderr, err)
		return 1
	}
	return code
}
