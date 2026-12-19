package forgetask

// tools/forge/tests/test_machine_list.py, one to one. The Python's MachineListTests ran the repository's Python mux
// over fake rex and herdr; forge reads only the registry document `loomux hosts --json` (or its former name, `mux
// hosts --json`) prints, so each case here gives forge the document loomux prints for that case's rex and herdr
// (tools/loomux/internal/dispatch/hosts_test.go pins how loomux composes it) and checks forge's side: order, names,
// one entry per SSH target, errors, missing sources. RegistryTests fake loomux itself, as the Python's faked mux.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// fakeScript is the Python suite's FAKE: it logs its argv, then answers from $FAKE_DIR/<name>.out (exit code in
// <name>.code, stderr in <name>.err, a delay in <name>.sleep).
const fakeScript = `#!/bin/sh
name=$(basename "$0")
printf '%s\n' "$name $*" >> "$FAKE_DIR/calls.log"
[ -f "$FAKE_DIR/$name.sleep" ] && sleep "$(cat "$FAKE_DIR/$name.sleep")"
[ -f "$FAKE_DIR/$name.out" ] && cat "$FAKE_DIR/$name.out"
[ -f "$FAKE_DIR/$name.err" ] && cat "$FAKE_DIR/$name.err" >&2
exit "$(cat "$FAKE_DIR/$name.code" 2>/dev/null || echo 0)"
`

// fakeSSHResolve is `ssh -G TARGET`: what ~/.ssh/config would resolve; box is an alias of me@box.tail1234.ts.net.
const fakeSSHResolve = `#!/bin/sh
printf '%s\n' "ssh $*" >> "$FAKE_DIR/calls.log"
[ "$1" = -G ] || exit 255
case "$2" in
  box) printf 'user me\nhostname box.tail1234.ts.net\nport 22\nidentityagent none\n' ;;
  *@*) printf 'user %s\nhostname %s\nport 22\nidentityagent none\n' "${2%@*}" "${2#*@}" ;;
  *) printf 'user other\nhostname %s\nport 22\nidentityagent none\n' "$2" ;;
esac
`

type listFixture struct {
	t         *testing.T
	base, bin string
	env       []string
}

func newListFixture(t *testing.T) *listFixture {
	base := neutralDir(t)
	l := &listFixture{t: t, base: base, bin: filepath.Join(base, "bin")}
	must(t, os.MkdirAll(l.bin, 0o755))
	l.writeFake("ssh", fakeSSHResolve)
	l.env = []string{"PATH=" + gokit.SystemPath(l.bin), "FAKE_DIR=" + base, "HOME=" + filepath.Join(base, "home")}
	return l
}

func (l *listFixture) writeFake(name, body string) {
	must(l.t, os.WriteFile(filepath.Join(l.bin, name), []byte(body), 0o755))
}

func (l *listFixture) file(name, text string) {
	must(l.t, os.WriteFile(filepath.Join(l.base, name), []byte(text), 0o644))
}

// registry makes mux print document (a string as it is) with exit code and stderr.
func (l *listFixture) registry(document any, code int, stderr string) {
	l.writeFake("mux", fakeScript)
	text, ok := document.(string)
	if !ok {
		text = dumps(document)
	}
	l.file("mux.out", text)
	l.file("mux.code", itoaInt(code))
	l.file("mux.err", stderr)
}

func itoaInt(n int) string { return strconv.Itoa(n) }

func (l *listFixture) calls() []string {
	data, err := os.ReadFile(filepath.Join(l.base, "calls.log"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (l *listFixture) list(environ []string) *MachineList {
	a := newApp(Deps{Environ: l.env})
	a.settings()
	return a.savedMachines(environ)
}

func (l *listFixture) listWith(change func(a *app)) *MachineList {
	a := newApp(Deps{Environ: l.env})
	a.settings()
	change(a)
	return a.savedMachines(nil)
}

// row is one machine as the Python's summary() gave it (exported fields: equal compares their JSON).
type row struct {
	Name, Source, Target string
	Enabled              bool
	HerdrID, Skipped     string
}

func summary(listing *MachineList) []row {
	rows := []row{}
	for _, m := range listing.Machines {
		rows = append(rows, row{m.Name(), m.Source, m.Target, m.Enabled, m.HerdrID, m.Skipped})
	}
	return rows
}

// host is one registry host; listings: source -> [status, error].
func host(backend, name string, id, target any, enabled any, unusable any) jsonMap {
	return jsonMap{"backend": backend, "name": name, "id": id, "enabled": enabled, "ssh_target": target, "unusable": unusable}
}

func document(backend any, listings map[string][2]any, hosts ...jsonMap) any {
	table := jsonMap{}
	for _, source := range []string{"rex", "herdr"} {
		entry, ok := listings[source]
		if !ok {
			entry = [2]any{"listed", nil}
		}
		table[source] = jsonMap{"command": listingName[source], "status": entry[0], "error": entry[1]}
	}
	list := []any{}
	for _, h := range hosts {
		list = append(list, h)
	}
	return jsonMap{"schema": 1, "backend": backend, "listings": table, "hosts": list}
}

func errorsOf(listing *MachineList) map[string]string {
	if listing.Errors == nil {
		return map[string]string{}
	}
	return listing.Errors
}

func missingOf(listing *MachineList) []string {
	var sources []string
	for _, source := range backends {
		if listing.Missing[source] {
			sources = append(sources, source)
		}
	}
	return sources
}

func (l *listFixture) sshCalls() int {
	count := 0
	for _, call := range l.calls() {
		if strings.HasPrefix(call, "ssh") {
			count++
		}
	}
	return count
}

func TestHerdrOnlyIsTodaysListAndAMissingRexIsSilent(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("herdr", map[string][2]any{"rex": {"missing", "rex not found"}},
		host("herdr", "box2", "m1", "me@box2", true, nil), host("herdr", "m2", "m2", "me@m2", false, nil)), 0, "")
	listing := l.list(nil)
	equal(t, summary(listing), []row{{"box2", "herdr", "me@box2", true, "m1", ""}, {"m2", "herdr", "me@m2", false, "m2", ""}})
	equal(t, errorsOf(listing), map[string]string{})
	equal(t, missingOf(listing), []string{"rex"})
	equal(t, []string{listing.Kinds(), listing.Listings()}, []string{"Herdr machine", "herdr machine list"})
	equal(t, l.sshCalls(), 0) // no dedupe needed, no ssh -G
}

func TestRexOnlyNeverAutostartsAndSkipsAHostWithoutSSH(t *testing.T) {
	l := newListFixture(t)
	tailnet := "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.tail1234.ts.net, unix:///tmp/rex.sock)"
	l.registry(document("herdr", map[string][2]any{"herdr": {"missing", "herdr not found"}},
		host("rex", "box3", nil, "me@box3", true, nil),
		host("rex", "port", nil, "ssh://me@port.example:2222", true, nil),
		host("rex", "tailnet", nil, nil, true, tailnet),
		host("rex", "bare", nil, nil, true, "no ssh:// endpoint to drive it over SSH (endpoints: none)"),
		host("rex", "evil", nil, nil, true, "no ssh:// endpoint to drive it over SSH (endpoints: ssh://-oProxyCommand=x)")),
		0, "")
	listing := l.list(nil)
	equal(t, l.calls()[0], "mux hosts --json --timeout=30")
	equal(t, missingOf(listing), []string{"herdr"})
	names := map[string]SavedMachine{}
	var order []string
	for _, m := range listing.Machines {
		names[m.Label] = m
		order = append(order, m.Label)
	}
	equal(t, order, []string{"box3", "port", "tailnet", "bare", "evil"})
	equal(t, names["box3"].Target, "me@box3")
	equal(t, names["box3"].Name(), "box3 (Rex host)")
	equal(t, names["port"].Target, "ssh://me@port.example:2222")
	equal(t, names["tailnet"].Target, "")
	equal(t, names["tailnet"].Skipped, tailnet)
	contains(t, names["bare"].Skipped, "endpoints: none")
	equal(t, names["evil"].Target, "") // an option-like target never reaches ssh
	equal(t, listing.Kinds(), "Rex host")
}

func TestRex101NestedRowsAndFlatRowsBothList(t *testing.T) {
	// How loomux reads Rex 1.0.1's nested and flat rows is loomux's (hosts_test.go's
	// TestRex101NestedRowsFlatRowsAndDisabledHosts); forge lists the hosts it prints.
	l := newListFixture(t)
	l.registry(document("herdr", nil, host("rex", "box2", "host:01a2", "me@192.0.2.10", true, nil)), 0, "")
	equal(t, summary(l.list(nil)), []row{{"box2 (Rex host)", "rex", "me@192.0.2.10", true, "", ""}})
	l.registry(document("herdr", nil, host("rex", "flat", nil, "me@flat", true, nil)), 0, "")
	equal(t, summary(l.list(nil)), []row{{"flat (Rex host)", "rex", "me@flat", true, "", ""}})
}

func bothHosts(backend any) any {
	tailnet := "no ssh:// endpoint to drive it over SSH (endpoints: box.tail1234.ts.net)"
	return document(backend, nil,
		host("rex", "Box", nil, "me@box.tail1234.ts.net", true, nil), host("rex", "solo", nil, "me@solo", true, nil),
		host("rex", "box-tailnet", nil, nil, true, tailnet),
		host("herdr", "box", "h-box", "box", true, nil), host("herdr", "other", "h-other", "me@other", true, nil))
}

func TestBothDedupeByResolvedSSHTargetAndThisMachinesBackendComesFirst(t *testing.T) {
	l := newListFixture(t)
	tailnet := "no ssh:// endpoint to drive it over SSH (endpoints: box.tail1234.ts.net)"
	l.registry(bothHosts("rex"), 0, "")
	listing := l.list(nil)
	equal(t, summary(listing), []row{
		{"Box", "rex", "me@box.tail1234.ts.net", true, "h-box", ""}, // Herdr's alias of it
		{"solo", "rex", "me@solo", true, "", ""},
		{"box-tailnet", "rex", "", true, "", tailnet},
		{"other (Herdr machine)", "herdr", "me@other", true, "h-other", ""}})
	equal(t, listing.Machines[0].Also, "herdr")
	truth(t, listing.Machines[0].Matches("h-box"))
	equal(t, []string{listing.Kinds(), listing.Listings()}, []string{"Rex host or Herdr machine", "rex hosts, herdr machine list"})
	// The same lists with Herdr chosen: the mirror image, the Herdr machine wins the shared target.
	l.registry(bothHosts("herdr"), 0, "")
	listing = l.list(nil)
	equal(t, summary(listing), []row{
		{"box", "herdr", "box", true, "h-box", ""},
		{"other", "herdr", "me@other", true, "h-other", ""},
		{"solo (Rex host)", "rex", "me@solo", true, "", ""},
		{"box-tailnet (Rex host)", "rex", "", true, "", tailnet}})
	equal(t, listing.Machines[0].Also, "rex")
	equal(t, []string{listing.Kinds(), listing.Listings()}, []string{"Herdr machine or Rex host", "herdr machine list, rex hosts"})
}

func TestThisMachinesBackendFollowsMuxBackendSelection(t *testing.T) {
	// The selection itself (LOOMUX_BACKEND, the pane, the config file, an invalid value) is loomux's (hosts_test.go's
	// TestNoBackendChosenStillListsAndAnInvalidChoiceIsNoneWithAWarning): forge
	// follows the document's backend, and with none, every entry names its source, in BACKENDS order, the shared
	// target kept once and recording the other source.
	l := newListFixture(t)
	l.registry(bothHosts("herdr"), 0, "")
	equal(t, l.list(nil).Machines[0].Name(), "box")
	l.registry(bothHosts(nil), 0, "")
	listing := l.list(nil)
	equal(t, listing.Local, "")
	var names []string
	for _, m := range listing.Machines {
		names = append(names, m.Name())
	}
	equal(t, names, []string{"Box (Rex host)", "solo (Rex host)", "box-tailnet (Rex host)", "other (Herdr machine)"})
	equal(t, []string{listing.Machines[0].Also, listing.Machines[0].HerdrID}, []string{"herdr", "h-box"})
}

func TestDisabledEntriesStayListedAsDisabled(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("herdr", nil, host("rex", "paused", nil, "me@paused", false, nil),
		host("rex", "gone", nil, "me@gone", false, nil), host("herdr", "off", "off", "me@off", false, nil)), 0, "")
	var got [][2]any
	for _, m := range l.list(nil).Machines {
		got = append(got, [2]any{m.Label, m.Enabled})
	}
	equal(t, got, [][2]any{{"off", false}, {"paused", false}, {"gone", false}})
}

func TestAFailingOrHungCLIIsAnErrorForItsSourceOnly(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("herdr", map[string][2]any{"rex": {"failed", "rex hosts failed: rex: cannot reach the server"}},
		host("herdr", "m1", "m1", "me@m1", true, nil)), 1, "")
	listing := l.list(nil)
	equal(t, errorsOf(listing), map[string]string{"rex": "rex hosts failed: rex: cannot reach the server"})
	equal(t, len(listing.Machines), 1)
	l.registry(document("herdr", map[string][2]any{"herdr": {"failed",
		"cannot list the saved Herdr machines: herdr machine list timed out after 0.5 s"}}), 1, "")
	listing = l.list(nil)
	equal(t, listing.Errors["herdr"], "cannot list the saved Herdr machines: herdr machine list timed out after 0.5 s")
	equal(t, len(listing.Machines), 0)
}

func TestAnInvalidMuxBackendIsNoChoiceEvenInAPane(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("tmux", nil, host("herdr", "m1", "m1", "me@m1", true, nil)), 0, "")
	listing := l.list(nil)
	equal(t, listing.Local, "")
	equal(t, listing.Machines[0].Name(), "m1 (Herdr machine)")
}

func TestTheRexInsideRexAppListsWithoutRexOnPath(t *testing.T) {
	// Where mux finds rex (PATH, then Rex.app under HOME) is mux's (test_mux_hosts.py's
	// test_rex_from_the_app_bundle); forge lists what the document holds whatever rex mux ran.
	l := newListFixture(t)
	l.registry(document("herdr", map[string][2]any{"herdr": {"missing", "herdr not found"}},
		host("rex", "box3", nil, "me@box3", true, nil)), 0, "")
	listing := l.list(nil)
	equal(t, missingOf(listing), []string{"herdr"})
	equal(t, listing.Machines[0].Target, "me@box3")
}

func TestAnOptionLikeRexEndpointWithAPortIsSkipped(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("herdr", nil,
		host("rex", "evil", nil, nil, true, "no ssh:// endpoint to drive it over SSH (endpoints: ssh://-oProxyCommand=x:2222)"),
		host("rex", "good", nil, "ssh://me@good:2222", true, nil)), 0, "")
	names := map[string]SavedMachine{}
	for _, m := range l.list(nil).Machines {
		names[m.Label] = m
	}
	equal(t, names["evil"].Target, "")
	contains(t, names["evil"].Skipped, "ssh://-oProxyCommand=x:2222")
	equal(t, names["good"].Target, "ssh://me@good:2222")
}

func TestALiteralJSONNullListingIsAnErrorAndEmptyOutputNoMachine(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("herdr", map[string][2]any{"rex": {"failed", "rex hosts failed: unexpected JSON"},
		"herdr": {"failed", "herdr machine list failed: unexpected JSON"}}), 1, "")
	listing := l.list(nil)
	equal(t, len(listing.Machines), 0)
	equal(t, errorsOf(listing), map[string]string{"rex": "rex hosts failed: unexpected JSON",
		"herdr": "herdr machine list failed: unexpected JSON"})
	l.registry(document("herdr", nil), 0, "")
	listing = l.list(nil)
	equal(t, []any{len(listing.Machines), errorsOf(listing), missingOf(listing)}, []any{0, map[string]string{}, nil})
}

func TestTheCallersEnvironmentIsTheWholeLookups(t *testing.T) {
	// savedMachines(env) finds mux from env alone, never this run's PATH.
	l := newListFixture(t)
	l.registry(document("herdr", nil, host("herdr", "m1", "m1", "me@m1", true, nil)), 0, "")
	environ := l.env
	l.env = []string{"PATH=" + gokit.SystemPath(), "FAKE_DIR=" + l.base}
	listing := l.list(environ)
	equal(t, errorsOf(listing), map[string]string{})
	equal(t, listing.Machines[0].Name(), "m1")
}

func TestNoCLIAtAllListsNothing(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("herdr", map[string][2]any{"rex": {"missing", "rex not found"},
		"herdr": {"missing", "herdr not found"}}), 69, "")
	listing := l.list(nil)
	equal(t, []any{len(listing.Machines), errorsOf(listing), missingOf(listing)},
		[]any{0, map[string]string{}, []string{"rex", "herdr"}})
	equal(t, listing.Kinds(), "Herdr machine or Rex host") // both named, this machine's first
}

// RegistryTests: forge reads the machine registry, `mux hosts --json`, and nothing else.

var emptyRegistry = document(nil, nil)

func TestTheListIsTheRegistryMuxPrints(t *testing.T) {
	l := newListFixture(t)
	l.registry(document("rex", nil,
		host("rex", "box3", "host:01", "me@box3", true, nil),
		host("rex", "tailnet", nil, nil, false, "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.example)"),
		host("herdr", "box2", "m1", "me@box2", true, nil)), 0, "")
	listing := l.listWith(func(a *app) { a.listTimeout = 12 })
	equal(t, l.calls()[:1], []string{"mux hosts --json --timeout=12"})
	equal(t, summary(listing), []row{
		{"box3", "rex", "me@box3", true, "", ""}, // Rex is this machine's backend: plain labels, first
		{"tailnet", "rex", "", false, "", "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.example)"},
		{"box2 (Herdr machine)", "herdr", "me@box2", true, "m1", ""}})
	equal(t, []any{listing.Local, errorsOf(listing), missingOf(listing)}, []any{"rex", map[string]string{}, nil})
	for _, call := range l.calls() {
		truth(t, !strings.HasPrefix(call, "rex") && !strings.HasPrefix(call, "herdr"), call)
	}
}

func TestAListingMuxReportsMissingOrFailedIsThatSourcesOnly(t *testing.T) {
	l := newListFixture(t)
	l.registry(document(nil, map[string][2]any{"rex": {"missing", "rex not found (PATH, Rex.app)"},
		"herdr": {"failed", "herdr machine list failed: boom"}}), 1, "")
	listing := l.list(nil)
	equal(t, []any{len(listing.Machines), errorsOf(listing), missingOf(listing)},
		[]any{0, map[string]string{"herdr": "herdr machine list failed: boom"}, []string{"rex"}})
}

func TestNoUsableRegistryIsOneErrorAndNoMachine(t *testing.T) {
	l := newListFixture(t)
	listing := l.list(nil)
	equal(t, len(listing.Machines), 0)
	contains(t, listing.Errors["mux"], "mux not found")
	l.registry("", 2, "usage: mux backend [--json]\n") // a mux without `hosts`
	equal(t, l.list(nil).Errors, map[string]string{"mux": "mux hosts failed: usage: mux backend [--json]"})
	l.registry(jsonMap{"schema": 2, "listings": jsonMap{}, "hosts": []any{}}, 0, "")
	equal(t, l.list(nil).Errors, map[string]string{"mux": "mux hosts failed: unexpected JSON"})
	l.registry("not json", 0, "") // exit 0, garbage
	equal(t, l.list(nil).Errors, map[string]string{"mux": "mux hosts failed: its output is not JSON"})
	l.registry(jsonMap{"schema": 1, "backend": nil, "listings": jsonMap{}, "hosts": []any{}}, 0, "")
	l.file("mux.sleep", "5") // a hung mux: bounded by forge's own wait
	started := time.Now()
	listing = l.listWith(func(a *app) { a.listTimeout, a.muxMargin = 0.2, 0.2 })
	truth(t, time.Since(started) < 4*time.Second)
	equal(t, []any{len(listing.Machines), listing.Errors},
		[]any{0, map[string]string{"mux": "cannot list the saved machines: mux hosts timed out after 0.4 s"}})
}

// forge-task runs loomux (#310) where it is installed, its former name mux only where that alone is (a home the
// switchover has not reached), and names the one it ran; without either, loomux.
func TestTheRegistryIsLoomuxsOrItsFormerNamesWhereOnlyThatIsInstalled(t *testing.T) {
	l := newListFixture(t)
	equal(t, errorsOf(l.list(nil)), map[string]string{"mux": "cannot list the saved machines: loomux not found " +
		"(forge-task reads them from `loomux hosts --json`: sync the mux component)"})
	l.registry(emptyRegistry, 0, "")
	l.writeFake("loomux", fakeScript)
	l.file("loomux.out", "not json")
	equal(t, l.list(nil).Errors, map[string]string{"mux": "loomux hosts failed: its output is not JSON"})
	equal(t, l.calls(), []string{"loomux hosts --json --timeout=30"})
	must(t, os.Remove(filepath.Join(l.bin, "loomux")))
	equal(t, len(l.list(nil).Errors), 0)
	equal(t, l.calls()[1:], []string{"mux hosts --json --timeout=30"})
}

// A mux that is found but cannot be executed (its #! interpreter is missing) is the Python's FileNotFoundError too.
func TestAMuxWhoseInterpreterIsMissingIsNotFound(t *testing.T) {
	l := newListFixture(t)
	l.writeFake("mux", "#!/nonexistent/interpreter\n")
	equal(t, errorsOf(l.list(nil)), map[string]string{"mux": "cannot list the saved machines: mux not found " +
		"(forge-task reads them from `mux hosts --json`: sync the mux component)"})
}

func TestAnExitStatusMuxHostsNeverDocumentsIsNoRegistry(t *testing.T) {
	// 0, 1 and 69 come with its document; any other (a crash, a signal) is a failure, whatever it printed.
	l := newListFixture(t)
	l.registry(emptyRegistry, 3, "Traceback: boom\n")
	equal(t, l.list(nil).Errors, map[string]string{"mux": "mux hosts failed: Traceback: boom"})
	for _, status := range []int{0, 1, 69} {
		l.registry(emptyRegistry, status, "")
		equal(t, errorsOf(l.list(nil)), map[string]string{}, status)
	}
}

func TestUnparseableRegistryOutputIsOneErrorNeverACrash(t *testing.T) {
	l := newListFixture(t)
	l.registry(strings.Repeat("[", 100_000), 0, "") // nested past the JSON parser's depth
	equal(t, l.list(nil).Errors, map[string]string{"mux": "mux hosts failed: its output is not JSON"})
	l.writeFake("mux", fakeScript)
	l.file("mux.out", "\x80\x81 not utf-8")
	l.file("mux.err", "warn \xff\n")
	equal(t, l.list(nil).Errors, map[string]string{"mux": "mux hosts failed: its output is not JSON (warn �)"})
}

func TestAFloodingMuxIsCutAtTheOutputCap(t *testing.T) {
	l := newListFixture(t)
	l.writeFake("mux", "#!/bin/sh\nexec yes '{}'\n")
	started := time.Now()
	listing := l.listWith(func(a *app) { a.listTimeout, a.muxMargin = 10, 5 })
	truth(t, time.Since(started) < 10*time.Second)
	equal(t, listing.Errors, map[string]string{"mux": "mux hosts failed: its output is over 16777216 bytes"})
}

func TestAHostMuxGivesAnUnusableTargetOrNoBooleanEnabledIsSkipped(t *testing.T) {
	// The trust boundary: forge checks each host again, as it passes the target to ssh.
	l := newListFixture(t)
	h := func(name string, target, enabled any) jsonMap { return host("herdr", name, name, target, enabled, nil) }
	l.registry(document("herdr", nil, h("opt", "-oProxyCommand=x", true), h("blank", "   ", true),
		h("space", "me@a b", true), h("empty", "", true), h("number", 42, true), h("padded", " me@padded ", true),
		h("null-on", "me@n", nil), h("zero-on", "me@z", 0), h("text-on", "me@t", "yes"), h("off", "me@off", false),
		h("good", "me@good", true)), 0, "")
	unusable := "its SSH target from mux hosts is not usable: "
	equal(t, summary(l.list(nil)), []row{
		{"opt", "herdr", "", true, "opt", unusable + `"-oProxyCommand=x"`},
		{"blank", "herdr", "", true, "blank", unusable + `"   "`},
		{"space", "herdr", "", true, "space", unusable + `"me@a b"`},
		{"empty", "herdr", "", true, "empty", unusable + `""`},
		{"number", "herdr", "", true, "number", unusable + "42"},
		{"padded", "herdr", "me@padded", true, "padded", ""},
		{"null-on", "herdr", "", true, "null-on", "its `enabled` from mux hosts is not a boolean: null"},
		{"zero-on", "herdr", "", true, "zero-on", "its `enabled` from mux hosts is not a boolean: 0"},
		{"text-on", "herdr", "", true, "text-on", `its ` + "`enabled`" + ` from mux hosts is not a boolean: "yes"`},
		{"off", "herdr", "me@off", false, "off", ""},
		{"good", "herdr", "me@good", true, "good", ""}})
	equal(t, l.sshCalls(), 0) // one source: no ssh -G at all
}

func TestATargetWithANulOrAControlCharacterIsUnusableAndNothingRaises(t *testing.T) {
	l := newListFixture(t)
	h := func(name, target string) jsonMap { return host("herdr", name, name, target, true, nil) }
	l.registry(document("herdr", nil, h("nul", "me@a\x00b"), h("bell", "me@a\x07b"), h("delete", "me@a\x7fb"),
		h("good", "me@good")), 0, "")
	unusable := "its SSH target from mux hosts is not usable: "
	equal(t, summary(l.list(nil)), []row{
		{"nul", "herdr", "", true, "nul", unusable + `"me@a\u0000b"`},
		{"bell", "herdr", "", true, "bell", unusable + `"me@a\u0007b"`},
		{"delete", "herdr", "", true, "delete", unusable + `"me@a\u007fb"`},
		{"good", "herdr", "me@good", true, "good", ""}})
}

func TestResolveAndSSHTakeATargetSubprocessRefusesAsAFailure(t *testing.T) {
	// Past usableTarget (a direct caller): `ssh -G` with a NUL falls back to the target's own parts, and ssh() stops
	// with the reason.
	l := newListFixture(t)
	a := newApp(Deps{Environ: l.env})
	a.settings()
	equal(t, a.resolve("me@a\x00b"), [3]string{"me", "a\x00b", "22"})
	_, err := a.ssh("me@a\x00b", "true", 5, "", false)
	truth(t, err != nil && strings.Contains(err.Error(), "cannot run ssh"), err)
}
