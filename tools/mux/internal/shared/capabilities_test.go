package shared

// test_mux_provider_contract.py: the capability table against docs/mux.md, require_capability's exit 69, the seams.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// docsCapabilityTable is docs/mux.md's "### Capability differences" table: (capability, flag cell, rex, herdr).
func docsCapabilityTable(t *testing.T) [][4]string {
	_, here, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(here), "../../../../docs/mux.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == "### Capability differences" {
			start = index
		}
	}
	if start < 0 {
		t.Fatal("no Capability differences section in docs/mux.md")
	}
	var table []string
	for _, line := range lines[start+1:] {
		stripped := strings.TrimSpace(line)
		if strings.HasPrefix(stripped, "#") {
			break
		}
		if strings.HasPrefix(stripped, "|") {
			table = append(table, stripped)
		} else if len(table) > 0 {
			break
		}
	}
	cells := func(row string) []string {
		var out []string
		for _, cell := range strings.Split(strings.Trim(row, "|"), "|") {
			out = append(out, strings.TrimSpace(cell))
		}
		return out
	}
	if len(table) < 3 || strings.Join(cells(table[0])[:4], ",") != "Capability,Flag,Rex,Herdr" {
		t.Fatalf("unexpected table: %q", table)
	}
	var rows [][4]string
	for _, raw := range table[2:] {
		row := cells(raw)
		if len(row) < 4 {
			t.Fatalf("malformed capability row %q", raw)
		}
		rows = append(rows, [4]string{row[0], row[1], row[2], row[3]})
	}
	return rows
}

// test_capabilities_enum_matches_docs_mux_table_row_by_row
func TestCapabilitiesEnumMatchesDocsMuxTableRowByRow(t *testing.T) {
	rows := docsCapabilityTable(t)
	if len(rows) != len(AllCapabilities) {
		t.Fatalf("docs/mux.md has %d capability rows, the code %d", len(rows), len(AllCapabilities))
	}
	flag := regexp.MustCompile("^`([a-z0-9-]+)`$")
	for index, row := range rows {
		capability := AllCapabilities[index]
		match := flag.FindStringSubmatch(row[1])
		if match == nil || match[1] != capability.Flag {
			t.Fatalf("flag mismatch: docs %q, code %q", row[1], capability.Flag)
		}
		if !strings.HasPrefix(row[0], capability.Row) || strings.TrimSpace(capability.Gap) == "" {
			t.Fatalf("%s: row %q, docs %q", capability.Flag, capability.Row, row[0])
		}
	}
}

// test_backend_capabilities_match_docs_mux_yes_no_cells
func TestBackendCapabilitiesMatchDocsMuxYesNoCells(t *testing.T) {
	answer := regexp.MustCompile(`^(yes|no)(?:$|[:\s(])`)
	for column, backend := range map[int]string{2: "rex", 3: "herdr"} {
		var expected []Capability
		for _, row := range docsCapabilityTable(t) {
			var capability Capability
			for _, item := range AllCapabilities {
				if "`"+item.Flag+"`" == row[1] {
					capability = item
				}
			}
			match := answer.FindStringSubmatch(row[column])
			if match == nil {
				t.Fatalf("%s cell for %s must start with yes or no: %q", backend, row[1], row[column])
			}
			if HasCapability(backend, capability) != (match[1] == "yes") {
				t.Fatalf("disagreement on %s/%s", backend, capability.Flag)
			}
			if match[1] == "yes" {
				expected = append(expected, capability)
			}
		}
		got := map[string]bool{}
		for _, capability := range Capabilities[backend] {
			got[capability.Flag] = true
		}
		if len(got) != len(expected) {
			t.Fatalf("%s: %v, docs %v", backend, Capabilities[backend], expected)
		}
	}
}

// test_require_capability_exits_69_with_gap_text_when_missing
func TestRequireCapabilityExits69WithGapTextWhenMissing(t *testing.T) {
	for _, backend := range BackendNames {
		for _, capability := range AllCapabilities {
			var stderr bytes.Buffer
			err := RequireCapability(&stderr, backend, capability, "mux-test sub", "mux-test")
			if HasCapability(backend, capability) {
				if err != nil || stderr.Len() != 0 {
					t.Fatal(backend, capability.Flag, err)
				}
				continue
			}
			var exit *ExitError
			if !errors.As(err, &exit) || exit.Code != 69 {
				t.Fatal(backend, capability.Flag, err)
			}
			gap := CapabilityGap(backend, capability, "mux-test sub")
			for _, part := range []string{"mux-test: " + gap, capability.Flag, capability.Gap, BackendLabels[backend],
				"docs/mux.md", "nothing was changed (not a lane result)"} {
				if !strings.Contains(stderr.String(), part) {
					t.Fatalf("%q not in %q", part, stderr.String())
				}
			}
		}
	}
}

// test_unknown_backend_raises_key_error_on_capability_lookup: an unknown backend has no capability (Go's map lookup
// gives none; the provider factory refuses one: TestTheNamedProvidersAreTheBackendsAndAnUnknownOneIsRefused)
func TestUnknownBackendHasNoCapability(t *testing.T) {
	if _, ok := Capabilities["tmux"]; ok || HasCapability("tmux", PaneStateHook) {
		t.Fatal("tmux has capabilities")
	}
}

// test_seam_env_isolates_backend_and_sets_cli_vars
func TestSeamEnvIsolatesBackendAndSetsCLIVars(t *testing.T) {
	for _, tool := range []string{"lane", "mux-job", "mux-service"} {
		for _, backend := range BackendNames {
			other := "rex"
			if backend == "rex" {
				other = "herdr"
			}
			base := t.TempDir()
			bin, commands := filepath.Join(base, "fakes"), filepath.Join(base, "commands")
			env := Env{"PATH": "/usr/bin:/bin", "KEEP_ME": "yes"}
			for _, name := range Seams[tool][other].PaneEnv {
				env[name] = "stale-other-pane"
			}
			built := SeamEnv(tool, backend, bin, env, commands)
			if built[SelectEnv] != backend || built["KEEP_ME"] != "yes" ||
				built["PATH"] != bin+":"+commands+":/usr/bin:/bin" {
				t.Fatal(tool, backend, built)
			}
			for _, name := range Seams[tool][other].PaneEnv {
				if _, ok := built[name]; ok {
					t.Fatalf("%s %s kept %s", tool, backend, name)
				}
			}
			spec := Seams[tool][backend]
			for _, name := range spec.CLIEnv {
				if built[name] != filepath.Join(bin, spec.CLI) {
					t.Fatal(tool, backend, name, built[name])
				}
			}
		}
	}
}
