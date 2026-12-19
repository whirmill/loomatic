package dispatch

// `loomux hosts [--json]`, the machine registry, over the providers' listings, against fake rex and herdr CLIs on the
// environment's PATH, in this process (the port of mux's former test_mux_hosts.py). Its consumer, forge-task finish's
// machine list, is tested in tools/forge/internal/forgetask/machinelist_test.go.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const fakeCLI = `#!/bin/sh
name=$(basename "$0")
printf '%s\n' "$name $*" >> "$FAKE_DIR/calls.log"
[ -f "$FAKE_DIR/$name.sleep" ] && sleep "$(cat "$FAKE_DIR/$name.sleep")"
[ -f "$FAKE_DIR/$name.out" ] && cat "$FAKE_DIR/$name.out"
[ -f "$FAKE_DIR/$name.err" ] && cat "$FAKE_DIR/$name.err" >&2
exit "$(cat "$FAKE_DIR/$name.code" 2>/dev/null || echo 0)"
`

const tailnet = "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.tail1234.ts.net, unix:///tmp/rex.sock)"

type hostsCase struct {
	t    *testing.T
	base string
	bin  string
	home string
}

func newHosts(t *testing.T) *hostsCase {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	h := &hostsCase{t: t, base: base, bin: filepath.Join(base, "bin"), home: filepath.Join(base, "home")}
	os.Mkdir(h.bin, 0o755)
	os.Mkdir(h.home, 0o755)
	return h
}

func (h *hostsCase) write(name, text string) {
	os.WriteFile(filepath.Join(h.base, name), []byte(text), 0o644)
}

func (h *hostsCase) fake(name string) {
	os.WriteFile(filepath.Join(h.bin, name), []byte(fakeCLI), 0o755)
}

func (h *hostsCase) herdr(rows any, code string) {
	h.fake("herdr")
	if text, ok := rows.(string); ok {
		h.write("herdr.out", text)
	} else {
		data, _ := json.Marshal(rows)
		h.write("herdr.out", string(data))
	}
	h.write("herdr.code", code)
}

// rex writes `rex hosts --json` in Rex 1.0.1's shape: each host nested under "host" (flat: the bare rows).
func (h *hostsCase) rex(hosts any, code string, flat bool) {
	h.fake("rex")
	if rows, ok := hosts.([]any); ok && !flat {
		var nested []any
		for _, row := range rows {
			nested = append(nested, map[string]any{"host": row, "from": "home", "held": false})
		}
		if nested == nil {
			nested = []any{}
		}
		hosts = nested
	}
	data, _ := json.Marshal(map[string]any{"home": map[string]any{"label": "", "endpoint": "unix:///tmp/rex.sock",
		"this_machine": true}, "hash": "h", "hosts": hosts})
	h.write("rex.out", string(data))
	h.write("rex.code", code)
}

func (h *hostsCase) run(args []string, env ...string) (int, string, string) {
	values := shared.Env{"PATH": gokit.SystemPath(h.bin), "HOME": h.home, "FAKE_DIR": h.base}
	for _, pair := range env {
		key, value, _ := strings.Cut(pair, "=")
		values[key] = value
	}
	var out, errs bytes.Buffer
	code := Main("loomux", append([]string{"hosts"}, args...), Deps{Stdout: &out, Stderr: &errs, Env: values})
	return code, out.String(), errs.String()
}

type registryDoc struct {
	Schema   int                       `json:"schema"`
	Backend  *string                   `json:"backend"`
	Listings map[string]map[string]any `json:"listings"`
	Hosts    []map[string]any          `json:"hosts"`
}

func (h *hostsCase) registry(status int, args []string, env ...string) registryDoc {
	h.t.Helper()
	code, out, errs := h.run(append([]string{"--json"}, args...), env...)
	if code != status {
		h.t.Fatalf("exit %d, want %d: %s", code, status, errs)
	}
	var doc registryDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		h.t.Fatal(err, out)
	}
	return doc
}

func hostRow(backend, name string, target any, pairs ...any) map[string]any {
	row := map[string]any{"backend": backend, "name": name, "id": nil, "enabled": true, "ssh_target": target,
		"unusable": nil}
	for index := 0; index+1 < len(pairs); index += 2 {
		row[pairs[index].(string)] = pairs[index+1]
	}
	return row
}

func want(t *testing.T, got, expected any) {
	t.Helper()
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(expected)
	if string(a) != string(b) {
		t.Fatalf("got  %s\nwant %s", a, b)
	}
}

func has(t *testing.T, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("%q not in %q", part, text)
	}
}

type obj = map[string]any

func TestMain(m *testing.M) {
	if tool := os.Getenv(launcherTool); tool != "" {
		os.Exit(launcher(tool, os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

// test_both_backends_listed_in_backends_order_and_never_merged
func TestBothBackendsListedInBackendsOrderAndNeverMerged(t *testing.T) {
	h := newHosts(t)
	h.rex([]any{obj{"id": "host:01a2", "label": "box3", "endpoints": []any{"box3.tail1234.ts.net", "ssh://me@box3"}},
		obj{"label": "port", "endpoints": []any{"ssh://me@port.example:2222"}},
		obj{"label": "tailnet", "endpoints": []any{"tailnet.tail1234.ts.net", "unix:///tmp/rex.sock"}},
		obj{"label": "bare", "endpoints": nil},
		obj{"label": "evil", "endpoints": []any{"ssh://-oProxyCommand=x"}},
		obj{"label": "self", "this_machine": true, "endpoints": []any{"ssh://me@self"}}}, "0", false)
	h.herdr([]any{obj{"id": "m1", "label": "box2", "target": "me@box2", "enabled": true},
		obj{"id": "m2", "target": "me@m2", "enabled": false}, obj{"id": "m3", "label": "no-target"},
		obj{"target": "me@box3"}, obj{"id": "m4", "label": "opt", "target": "-oProxyCommand=x"}}, "0")
	doc := h.registry(0, nil, "LOOMUX_BACKEND=herdr")
	want(t, []any{doc.Schema, *doc.Backend}, []any{1, "herdr"})
	want(t, doc.Listings, obj{"rex": obj{"command": "rex hosts", "status": "listed", "error": nil},
		"herdr": obj{"command": "herdr machine list", "status": "listed", "error": nil}})
	want(t, doc.Hosts, []any{
		hostRow("rex", "box3", "me@box3", "id", "host:01a2"),
		hostRow("rex", "port", "ssh://me@port.example:2222"),
		hostRow("rex", "tailnet", nil, "unusable", tailnet),
		hostRow("rex", "bare", nil, "unusable", "no ssh:// endpoint to drive it over SSH (endpoints: none)"),
		hostRow("rex", "evil", nil, "unusable", "no ssh:// endpoint to drive it over SSH (endpoints: "+
			"ssh://-oProxyCommand=x)"),
		hostRow("herdr", "box2", "me@box2", "id", "m1"),
		hostRow("herdr", "m2", "me@m2", "id", "m2", "enabled", false),
		hostRow("herdr", "me@box3", "me@box3"),
		hostRow("herdr", "opt", nil, "id", "m4", "unusable", "its SSH target is not usable")})
	data, _ := os.ReadFile(filepath.Join(h.base, "calls.log"))
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if lines[0] > lines[1] {
		lines[0], lines[1] = lines[1], lines[0]
	}
	want(t, lines, []string{"herdr machine list --json", "rex hosts --json --autostart=false --timeout=10s"})
}

// test_rex_1_0_1_nested_rows_flat_rows_and_disabled_hosts
func TestRex101NestedRowsFlatRowsAndDisabledHosts(t *testing.T) {
	h := newHosts(t)
	h.rex([]any{obj{"label": "flat", "endpoints": []any{"ssh://me@flat"}},
		obj{"label": "paused", "endpoints": []any{"ssh://me@paused"}, "enabled": false},
		obj{"label": "gone", "endpoints": []any{"ssh://me@gone"}, "disabled": true},
		obj{"label": "self", "this_machine": true, "endpoints": []any{"ssh://me@self"}}}, "0", true)
	want(t, h.registry(0, nil, "LOOMUX_BACKEND=rex").Hosts, []any{hostRow("rex", "flat", "me@flat"),
		hostRow("rex", "paused", "me@paused", "enabled", false), hostRow("rex", "gone", "me@gone", "enabled", false)})
}

// test_rex_from_the_app_bundle
func TestRexFromTheAppBundle(t *testing.T) {
	h := newHosts(t)
	h.rex([]any{obj{"label": "box", "endpoints": []any{"ssh://me@box"}}}, "0", false)
	bundled := filepath.Join(h.home, shared.RexAppBin)
	os.MkdirAll(filepath.Dir(bundled), 0o755)
	os.Rename(filepath.Join(h.bin, "rex"), bundled)
	doc := h.registry(0, nil, "LOOMUX_BACKEND=rex")
	want(t, doc.Listings["rex"]["status"], "listed")
	want(t, doc.Hosts, []any{hostRow("rex", "box", "me@box")})
}

// test_no_backend_chosen_still_lists_and_an_invalid_choice_is_none_with_a_warning
func TestNoBackendChosenStillListsAndAnInvalidChoiceIsNoneWithAWarning(t *testing.T) {
	h := newHosts(t)
	h.herdr([]any{obj{"id": "m1", "label": "m1", "target": "me@m1"}}, "0")
	h.rex([]any{}, "0", false)
	doc := h.registry(0, nil)
	want(t, []any{doc.Backend, doc.Hosts}, []any{nil, []any{hostRow("herdr", "m1", "me@m1", "id", "m1")}})
	want(t, *h.registry(0, nil, "REX_BLOCK=block:1").Backend, "rex")
	config := filepath.Join(h.home, ".config/loomux/config.toml")
	os.MkdirAll(filepath.Dir(config), 0o755)
	os.WriteFile(config, []byte("backend = \"herdr\"\n"), 0o644)
	want(t, *h.registry(0, nil).Backend, "herdr")
	for _, text := range []string{"backend = \"tmux\"\n", "backend = \n"} {
		os.WriteFile(config, []byte(text), 0o644)
		code, out, errs := h.run([]string{"--json"})
		var doc registryDoc
		json.Unmarshal([]byte(out), &doc)
		want(t, []any{code, doc.Backend}, []any{0, nil})
		has(t, errs, "loomux hosts: no backend:")
	}
	code, out, errs := h.run([]string{"--json"}, "LOOMUX_BACKEND=tmux")
	var parsed registryDoc
	json.Unmarshal([]byte(out), &parsed)
	want(t, []any{code, len(parsed.Hosts)}, []any{0, 1})
	has(t, errs, "LOOMUX_BACKEND='tmux' is not one of rex, herdr")
}

// test_a_missing_cli_fails_clearly
func TestAMissingCLIFailsClearly(t *testing.T) {
	h := newHosts(t)
	h.herdr([]any{obj{"id": "m1", "label": "m1", "target": "me@m1"}}, "0")
	code, out, errs := h.run([]string{"--json"})
	want(t, code, 0)
	var doc registryDoc
	json.Unmarshal([]byte(out), &doc)
	want(t, doc.Listings["rex"], obj{"command": "rex hosts", "status": "missing", "error": "rex not found (PATH, Rex.app)"})
	want(t, len(doc.Hosts), 1)
	has(t, errs, "loomux hosts: rex hosts: not installed: rex not found")
	code, out, errs = h.run([]string{"--json"}, "LOOMUX_BACKEND=rex")
	want(t, code, 69)
	has(t, errs, "rex hosts: not installed (this machine's backend)")
	json.Unmarshal([]byte(out), &doc)
	want(t, len(doc.Hosts), 1)
	h.rex([]any{}, "127", false)
	want(t, h.registry(0, nil).Listings["rex"]["status"], "missing")
	os.Remove(filepath.Join(h.bin, "rex"))
	os.Remove(filepath.Join(h.bin, "herdr"))
	code, out, errs = h.run([]string{"--json"})
	want(t, code, 69)
	json.Unmarshal([]byte(out), &doc)
	want(t, doc.Listings["herdr"], obj{"command": "herdr machine list", "status": "missing",
		"error": "herdr not found on PATH"})
	has(t, errs, "neither rex nor herdr is installed")
	code, out, _ = h.run(nil)
	want(t, []any{code, out}, []any{69, "no saved Rex host or Herdr machine\n"})
}

// test_a_failing_or_hung_cli_is_an_error_for_its_backend_only
func TestAFailingOrHungCLIIsAnErrorForItsBackendOnly(t *testing.T) {
	h := newHosts(t)
	h.herdr([]any{obj{"id": "m1", "label": "m1", "target": "me@m1"}}, "0")
	h.rex([]any{}, "1", false)
	h.write("rex.err", "rex: cannot reach the server\n")
	code, out, errs := h.run([]string{"--json"})
	want(t, code, 1)
	var doc registryDoc
	json.Unmarshal([]byte(out), &doc)
	want(t, doc.Listings["rex"], obj{"command": "rex hosts", "status": "failed",
		"error": "rex hosts failed: rex: cannot reach the server"})
	want(t, len(doc.Hosts), 1)
	has(t, errs, "loomux hosts: rex hosts: rex hosts failed: rex: cannot reach the server")
	h.write("rex.code", "0")
	h.write("rex.out", "not json")
	want(t, h.registry(1, nil).Listings["rex"]["error"], "rex hosts failed: its output is not JSON")
	h.write("rex.out", `{"hosts": "nope"}`)
	want(t, h.registry(1, nil).Listings["rex"]["error"], "rex hosts failed: unexpected JSON")
	h.herdr(obj{"not": "a list"}, "0")
	want(t, h.registry(1, nil).Listings["herdr"]["error"], "herdr machine list failed: unexpected JSON")
	h.herdr([]any{obj{"id": "m1", "label": "m1", "target": "me@m1"}}, "0")
	h.write("herdr.sleep", "5")
	began := time.Now()
	doc = h.registry(1, []string{"--timeout", "0.5"})
	if time.Since(began) >= 4*time.Second {
		t.Fatal("not bounded")
	}
	want(t, doc.Listings["herdr"]["error"], "cannot list the saved Herdr machines: herdr machine list timed out after "+
		"0.5 s")
	want(t, len(doc.Hosts), 0)
	code, _, _ = h.run([]string{"--timeout", "0"})
	want(t, code, 2)
}

// test_a_literal_json_null_is_unexpected_json_and_empty_output_no_rows
func TestALiteralJSONNullIsUnexpectedJSONAndEmptyOutputNoRows(t *testing.T) {
	h := newHosts(t)
	h.fake("rex")
	h.write("rex.out", "null")
	h.herdr("null", "0")
	doc := h.registry(1, nil)
	want(t, []any{doc.Listings["rex"]["error"], doc.Listings["herdr"]["error"]}, []any{
		"rex hosts failed: unexpected JSON", "herdr machine list failed: unexpected JSON"})
	h.write("rex.out", "")
	h.herdr("", "0")
	doc = h.registry(0, nil)
	want(t, []any{doc.Listings["rex"]["status"], doc.Listings["herdr"]["status"], len(doc.Hosts)},
		[]any{"listed", "listed", 0})
}

// test_hostile_cli_output_is_a_failed_listing_never_a_crash
func TestHostileCLIOutputIsAFailedListingNeverACrash(t *testing.T) {
	h := newHosts(t)
	h.fake("rex")
	h.write("rex.out", strings.Repeat("[", 100000))
	h.fake("herdr")
	h.write("herdr.out", "\x80\x81 not utf-8")
	doc := h.registry(1, nil)
	want(t, []any{doc.Listings["rex"]["error"], doc.Listings["herdr"]["error"]}, []any{
		"rex hosts failed: its output is not JSON", "herdr machine list failed: its output is not JSON"})
	h.write("herdr.err", "boom \xff\n")
	h.write("herdr.code", "1")
	want(t, h.registry(1, nil).Listings["herdr"]["error"], "herdr machine list failed: boom �")
}

// test_a_flooding_cli_is_cut_at_the_output_cap
func TestAFloodingCLIIsCutAtTheOutputCap(t *testing.T) {
	h := newHosts(t)
	os.WriteFile(filepath.Join(h.bin, "herdr"), []byte("#!/bin/sh\nexec yes '[1]'\n"), 0o755)
	began := time.Now()
	doc := h.registry(1, []string{"--timeout", "20"})
	if time.Since(began) >= 15*time.Second {
		t.Fatal("not cut")
	}
	want(t, doc.Listings["herdr"]["error"], "herdr machine list failed: its output is over 4194304 bytes")
}

// test_the_timeout_is_a_finite_bounded_number_of_seconds
func TestTheTimeoutIsAFiniteBoundedNumberOfSeconds(t *testing.T) {
	h := newHosts(t)
	h.herdr([]any{}, "0")
	for _, value := range []string{"inf", "+inf", "nan", "-1", "0", "1e9"} {
		code, _, errs := h.run([]string{"--json", "--timeout", value})
		want(t, code, 2)
		has(t, errs, "not a positive number of seconds")
	}
	code, _, _ := h.run([]string{"--json", "--timeout", "86400"})
	want(t, code, 0)
}

// test_herdr_without_a_path_is_looked_up_on_the_default_path
func TestHerdrWithoutAPathIsLookedUpOnTheDefaultPath(t *testing.T) {
	h := newHosts(t)
	os.WriteFile(filepath.Join(h.bin, "herdr"), []byte("#!/bin/sh\necho '[{\"id\": \"m1\", \"target\": \"me@m1\"}]'\n"),
		0o755)
	saved := shared.DefaultPath
	shared.DefaultPath = h.bin
	t.Cleanup(func() { shared.DefaultPath = saved })
	listing := provider.NewHerdr("loomux-hosts").ListHosts(10, shared.Env{"HOME": h.home})
	want(t, []any{listing.Status, *listing.Hosts[0].SSHTarget}, []any{"listed", "me@m1"})
}

// test_the_herdr_listing_reads_path_never_herdr_bin_path
func TestTheHerdrListingReadsPathNeverHerdrBinPath(t *testing.T) {
	h := newHosts(t)
	os.WriteFile(filepath.Join(h.bin, "herdr"), []byte("#!/bin/sh\necho '[{\"id\": \"m1\", \"target\": \"me@m1\"}]'\n"),
		0o755)
	other := filepath.Join(h.base, "pane-herdr")
	os.WriteFile(other, []byte("#!/bin/sh\necho '[{\"id\": \"m2\", \"target\": \"me@m2\"}]'\n"), 0o755)
	listing := provider.NewHerdr("loomux-hosts").ListHosts(10, shared.Env{"PATH": h.bin, "HOME": h.home,
		"HERDR_BIN_PATH": other})
	want(t, []any{listing.Status, *listing.Hosts[0].SSHTarget}, []any{"listed", "me@m1"})
}

// test_a_target_with_a_nul_or_a_control_character_is_listed_unusable
func TestATargetWithANulOrAControlCharacterIsListedUnusable(t *testing.T) {
	h := newHosts(t)
	h.rex([]any{obj{"label": "nul", "endpoints": []any{"ssh://me@a\u0000b", "ssh://me@nul2"}},
		obj{"label": "bell", "endpoints": []any{"ssh://me@a\u0007b"}}}, "0", false)
	h.herdr([]any{obj{"id": "m1", "label": "nul", "target": "me@a\u0000b"}, obj{"id": "m2", "target": "me@a\u001bb"},
		obj{"id": "m3", "target": "me@ok"}}, "0")
	var rows [][]any
	for _, row := range h.registry(0, nil).Hosts {
		rows = append(rows, []any{row["backend"], row["name"], row["ssh_target"]})
	}
	want(t, rows, [][]any{{"rex", "nul", "me@nul2"}, {"rex", "bell", nil}, {"herdr", "nul", nil}, {"herdr", "m2", nil},
		{"herdr", "m3", "me@ok"}})
	want(t, provider.UsableTarget("me@a\x00b"), "")
	want(t, provider.SSHTarget("ssh://me@a\x00b"), "")
	for _, endpoint := range []string{"ssh://me@a\nb", "ssh://me@a\rb", "ssh://me@a\tb", "ssh://me@ab\n",
		"ssh://me@a b", "ssh://me@ab/\x7f"} {
		want(t, provider.SSHTarget(endpoint), "")
	}
	for _, target := range []string{"me@a\nb", "me@a\rb", "me@a\tb", "me@a b"} {
		want(t, provider.UsableTarget(target), "")
	}
	want(t, provider.SSHTarget("ssh://me@ab"), "me@ab")
}

// test_a_listing_command_subprocess_refuses_is_a_failed_listing
func TestAListingCommandSubprocessRefusesIsAFailedListing(t *testing.T) {
	h := newHosts(t)
	h.fake("rex")
	listing := provider.NewRex("loomux-hosts").ListHosts(10, shared.Env{"PATH": h.bin, "HOME": h.home, "BAD": "a\x00b"})
	want(t, listing.Status, "failed")
	has(t, *listing.Error, "cannot list the saved Rex hosts")
}

// test_the_plain_listing
func TestThePlainListing(t *testing.T) {
	h := newHosts(t)
	h.rex([]any{obj{"label": "box3", "endpoints": []any{"ssh://me@box3"}},
		obj{"label": "tailnet", "endpoints": []any{"tailnet.tail1234.ts.net", "unix:///tmp/rex.sock"}}}, "0", false)
	h.herdr([]any{obj{"id": "m2", "label": "longer-name", "target": "me@m2", "enabled": false}}, "0")
	code, out, errs := h.run(nil)
	if code != 0 {
		t.Fatal(errs)
	}
	want(t, strings.Split(strings.TrimRight(out, "\n"), "\n"), []string{"rex    box3         me@box3",
		"rex    tailnet      -  (" + tailnet + ")", "herdr  longer-name  me@m2  (disabled)"})
}

// test_docs_describe_the_schema
func TestDocsDescribeTheSchema(t *testing.T) {
	h := newHosts(t)
	text, err := os.ReadFile(gokit.RepoPath(t, "docs/loomux.md"))
	if err != nil {
		t.Fatal(err)
	}
	section := string(text)[strings.Index(string(text), "\n## Machine registry\n"):]
	section = section[:strings.Index(section[1:], "\n## ")+1]
	h.rex([]any{obj{"label": "box3", "endpoints": []any{"ssh://me@box3"}}}, "0", false)
	_, out, _ := h.run([]string{"--json"})
	var doc map[string]any
	json.Unmarshal([]byte(out), &doc)
	keys := []string{}
	for key := range doc {
		keys = append(keys, key)
	}
	for key := range doc["listings"].(map[string]any)["rex"].(map[string]any) {
		keys = append(keys, key)
	}
	for key := range doc["hosts"].([]any)[0].(map[string]any) {
		keys = append(keys, key)
	}
	documented := map[string]bool{}
	for _, match := range regexp.MustCompile(`"([a-z_]+)"`).FindAllStringSubmatch(section, -1) {
		documented[match[1]] = true
	}
	for _, key := range append(keys, "listed", "missing", "failed") {
		if !documented[key] {
			t.Errorf("%s is not in docs/loomux.md's Machine registry", key)
		}
	}
}
