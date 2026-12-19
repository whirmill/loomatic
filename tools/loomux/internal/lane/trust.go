package lane

// The workspace-trust dialogs of Claude Code, Antigravity (`agy`) and Codex, and the session trust of agy and Codex
// (trust.py). One rule answers them all: this machine's Claude trusts a checkout whose normalized origin is the
// lane's. An agy or Codex lane gets that trust for its session only, never saved.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Harness is a harness's trust dialog and the option that trusts, as messages say it.
type Harness struct {
	Name   string
	Dialog TrustDialog
	Yes    string
}

// Harnesses are the harnesses whose trust dialog a lane answers.
var Harnesses = map[string]Harness{
	"claude": {"Claude", ClaudeTrust, "Yes, I trust this folder"},
	"agy":    {"Antigravity", AgyTrust, "Yes, I trust this folder"},
	"codex":  {"Codex", CodexTrust, "1. Trust and continue"},
}

// SessionTrust are the harnesses a lane trusts for its session.
var SessionTrust = []string{"agy", "codex"}

// AgySession is agy's --settings base: its Default agent mode.
var AgySession = jsonvalue.NewObject("agentMode", "")

// claudeProjects is the projects table of this machine's Claude config, nil when unreadable.
func claudeProjects() (*jsonvalue.Object, bool) {
	config := filepath.Join(userHome(), ".claude.json")
	if home := os.Getenv("CLAUDE_CONFIG_DIR"); home != "" {
		config = filepath.Join(expandUser(home), ".claude.json")
	}
	data, err := os.ReadFile(config)
	if err != nil {
		return nil, false
	}
	value, err := jsonvalue.Decode(data)
	if err != nil {
		return nil, false
	}
	root, ok := value.(*jsonvalue.Object)
	if !ok {
		return nil, false // AttributeError: .get on a non-object
	}
	projects, ok := root.Value("projects").(*jsonvalue.Object)
	return projects, ok
}

// trustedKeys are the projects' keys with hasTrustDialogAccepted true that are a checkout's top level, with their
// normalized origin ("" for none), in order.
func trustedKeys(each func(key, origin string) bool) {
	projects, ok := claudeProjects()
	if !ok {
		return
	}
	for _, key := range projects.Keys() {
		project, ok := projects.Value(key).(*jsonvalue.Object)
		if !ok || project.Value("hasTrustDialogAccepted") != true {
			continue
		}
		if !exists(filepath.Join(key, ".git")) {
			continue
		}
		if !each(key, shared.NormalizeRemote(GitOrigin(key))) {
			return
		}
	}
}

// ClaudeTrustedCheckout is a checkout this machine's Claude trusts whose normalized origin is origin ("" for none).
// Only the projects' keys and their hasTrustDialogAccepted flags are read.
func ClaudeTrustedCheckout(origin string) string {
	found := ""
	trustedKeys(func(key, keyOrigin string) bool {
		if keyOrigin == origin {
			found = key
			return false
		}
		return true
	})
	return found
}

// TrustedOrigins is each normalized origin this machine's Claude trusts, with the checkout that carries it (the
// coordinator's same-origin trust decision for a lane it forwards).
func TrustedOrigins() *jsonvalue.Object {
	found := jsonvalue.NewObject()
	trustedKeys(func(key, origin string) bool {
		if origin != "" && !found.Has(origin) {
			found.Set(origin, key)
		}
		return true
	})
	return found
}

// forwardedTrust is a forwarded start's trust decision and the coordinator's machine; ok false for a start typed here.
func forwardedTrust() (map[string]string, string, bool) {
	if Forwarded == nil {
		return nil, "", false
	}
	origins := map[string]string{}
	if given, ok := Forwarded.Start.Value("trust").(*jsonvalue.Object); ok {
		for _, key := range given.Keys() {
			origins[key] = jsonvalue.Str(given.Value(key))
		}
	}
	return origins, Forwarded.Machine(), true
}

// TrustRule is (normalized origin, the trusted checkout, why not, the lane's paths) under the same-origin trust rule.
func TrustRule(cwd string) (string, string, string, []string) {
	raw, paths := GitOrigin(cwd), LanePaths(cwd)
	origin := shared.NormalizeRemote(raw)
	trusted, config := "", ""
	if origins, machine, ok := forwardedTrust(); ok {
		if origin != "" {
			trusted = origins[origin]
		}
		config = fmt.Sprintf("the coordinator's Claude config (on %s)", machine)
	} else {
		if origin != "" {
			trusted = ClaudeTrustedCheckout(origin)
		}
		config = "this machine's Claude config"
	}
	why := ""
	switch {
	case trusted != "":
	case origin != "":
		why = fmt.Sprintf("no checkout with origin %s is trusted in %s", origin, config)
	default:
		why = fmt.Sprintf("%s on this machine has no network origin remote", cwd)
	}
	return origin, trusted, why, paths
}

// trusting is who trusts the checkout, in messages.
func trusting() string {
	if _, machine, ok := forwardedTrust(); ok {
		return fmt.Sprintf("the coordinator's Claude (on %s)", machine)
	}
	return "this machine's Claude"
}

// ReadCommand is how to read a lane's screen in full: Herdr's own read, or the lane tool's on another backend.
func ReadCommand(name string) string {
	if backend, _ := CurrentName(); backend != "herdr" {
		return fmt.Sprintf("%s read %s", Tool, name)
	}
	return fmt.Sprintf("herdr agent read %s --source recent-unwrapped", name)
}

// AcceptTrust answers the harness's trust dialog "yes" when the coordinator trusts the same repository; it returns
// why. A LaneError (exit 3) when the dialog is another one, or no checkout of the lane's repository is trusted.
func AcceptTrust(name, pane, cwd, kind string) (string, error) {
	harness := Harnesses[kind]
	refusal := fmt.Sprintf("%s (%s) stopped on a dialog at startup: read it in full with %s", name, pane,
		ReadCommand(name))
	where := "this machine"
	screen := LaneScreen(name)
	cursor, yes, found := harness.Dialog.Find(screen)
	if !found {
		return "", FailCode(3, "%s, then %s", refusal, DialogRule)
	}
	origin, trusted, why, _ := TrustRule(cwd)
	if trusted == "" {
		return "", FailCode(3, "%s. It is %s's workspace-trust dialog, left unanswered: %s", refusal, harness.Name, why)
	}
	if cursor != yes {
		key := "up"
		if yes > cursor {
			key = "down"
		}
		steps := yes - cursor
		if steps < 0 {
			steps = -steps
		}
		keys := make([]string, steps)
		for index := range keys {
			keys[index] = key
		}
		if err := SendKeys(name, keys...); err != nil {
			return "", err
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(300 * time.Millisecond)
			if now, wanted, ok := harness.Dialog.Find(LaneScreen(name)); ok && now == wanted {
				cursor = yes
				break
			}
		}
	}
	if cursor != yes {
		return "", FailCode(3, "%s. It is %s's workspace-trust dialog; the cursor did not reach \"%s\", nothing was "+
			"confirmed: answer it there", refusal, harness.Name, harness.Yes)
	}
	if err := SendKeys(name, "enter"); err != nil {
		return "", err
	}
	reason := fmt.Sprintf("workspace trust accepted: %s trusts %s, a checkout of the same repository (%s) as %s on %s",
		trusting(), trusted, origin, cwd, where)
	Log(StatePath(name, ".log"), reason)
	state, failure, err := WaitState(name, []string{"idle", "done"}, TrustReadyMS)
	if err != nil {
		return "", err
	}
	if state != "" {
		return reason, nil
	}
	look, err := LaneLook(name, true, nil)
	if err != nil {
		return "", err
	}
	if look.State == "blocked" {
		return "", FailCode(3, "%s; then %s (another one)", reason, refusal)
	}
	return "", Fail("%s; then it was not ready within %d s (%s): read it with %s", reason, TrustReadyMS/1000,
		orDefault(failure, "None"), ReadCommand(name))
}

// LanePaths is the lane's directory as agy may key it: as given, and resolved.
func LanePaths(cwd string) []string {
	paths := []string{cwd}
	if real := realpath(cwd); real != cwd {
		paths = append(paths, real)
	}
	return paths
}

// AgySessionSettings is agy's --settings for a lane: Default agent mode, and session-only trust when granted.
func AgySessionSettings(trustedPaths []string) string {
	settings := AgySession.Copy()
	if len(trustedPaths) > 0 {
		settings.Set("trustedWorkspaces", stringsAny(trustedPaths))
	}
	return compactJSON(settings)
}

// compactJSON is json.dumps(value, separators=(",", ":")).
func compactJSON(value any) string {
	text, err := jsonvalue.Dumps(value, jsonout.Options{Compact: true})
	if err != nil {
		panic(err)
	}
	return text
}

// SessionTrustOf is (the paths to trust for the session, what start prints) for an agy or Codex lane in cwd.
func SessionTrustOf(kind, cwd string) ([]string, string) {
	where := "this machine"
	what := "Codex folder"
	if kind == "agy" {
		what = "agy workspace"
	}
	origin, trusted, why, paths := TrustRule(cwd)
	if trusted == "" {
		return nil, fmt.Sprintf("%s trust not granted: %s", what, why)
	}
	return paths, fmt.Sprintf("%s trusted for this session only: %s trusts %s, a checkout of the same repository (%s) "+
		"as %s on %s", what, trusting(), trusted, origin, cwd, where)
}

// AgySeed is SessionTrustOf for an agy lane.
func AgySeed(cwd string) ([]string, string) { return SessionTrustOf("agy", cwd) }

// CodexSessionOverride is Codex's `-c` value trusting paths for this session only: the whole [projects] table as one
// inline table (JSON escapes as TOML does; a raw DEL escaped too).
func CodexSessionOverride(paths []string) string {
	entries := make([]string, len(paths))
	for index, path := range paths {
		quoted, err := jsonvalue.Dumps(path, jsonout.Options{UTF8: true})
		if err != nil {
			panic(err)
		}
		entries[index] = strings.ReplaceAll(quoted, "\x7f", `\u007f`) + `={trust_level="trusted"}`
	}
	return "projects={" + strings.Join(entries, ",") + "}"
}
