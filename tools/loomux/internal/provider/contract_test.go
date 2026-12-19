package provider_test

// test_mux_provider_contract.py: capabilities, identity and workspaces, opening panes.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/dispatch"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func allCapabilities() []shared.Capability { return shared.AllCapabilities }

// test_each_capability_is_declared_and_a_missing_one_exits_69_naming_the_gap
func TestEachCapabilityIsDeclaredAndAMissingOneExits69NamingTheGap(t *testing.T) {
	for _, name := range shared.BackendNames {
		p := provider.New(name, "loomux-job")
		want(t, p.Capabilities(), shared.Capabilities[name])
		for _, capability := range allCapabilities() {
			declared := false
			for _, item := range shared.Capabilities[name] {
				declared = declared || item == capability
			}
			if provider.Has(p, capability) != declared {
				t.Fatalf("%s %s: Has %v", name, capability.Flag, !declared)
			}
			var stderr bytes.Buffer
			err := provider.Require(&stderr, p, capability, "mux-test sub", "mux-test")
			if declared {
				if err != nil || stderr.Len() != 0 {
					t.Fatalf("%s %s: %v %q", name, capability.Flag, err, stderr.String())
				}
				continue
			}
			var exit *shared.ExitError
			if !errors.As(err, &exit) || exit.Code != 69 {
				t.Fatalf("%s %s: %v, want exit 69", name, capability.Flag, err)
			}
			text := stderr.String()
			contains(t, text, "lacks capability "+capability.Flag)
			contains(t, text, shared.BackendLabels[name])
			contains(t, text, "nothing was changed (not a lane result)")
		}
	}
}

// test_the_named_providers_are_the_backends_and_an_unknown_one_is_refused
func TestTheNamedProvidersAreTheBackendsAndAnUnknownOneIsRefused(t *testing.T) {
	for _, name := range shared.BackendNames {
		p := provider.New(name, "loomux-job")
		want(t, []string{p.Name(), p.Label()}, []string{name, shared.BackendLabels[name]})
	}
	defer func() {
		if recover() == nil {
			t.Fatal("tmux accepted")
		}
	}()
	provider.New("tmux", "loomux-job")
}

// test_mux_backend_and_its_variable_select_the_provider
func TestMuxBackendAndItsVariableSelectTheProvider(t *testing.T) {
	base := t.TempDir()
	os.MkdirAll(filepath.Join(base, "loomux"), 0o755)
	os.WriteFile(filepath.Join(base, "loomux/config.toml"), []byte("backend = \"herdr\"\n"), 0o644)
	env := shared.Env{"XDG_CONFIG_HOME": base, "HOME": base}
	selected := func(env shared.Env) string {
		chosen, err := dispatch.SelectBackend(env)
		if err != nil {
			t.Fatal(err)
		}
		if chosen == nil {
			return ""
		}
		return chosen.Backend
	}
	want(t, selected(env), "herdr")
	env["LOOMUX_BACKEND"] = "rex"
	want(t, selected(env), "rex")
	want(t, selected(shared.Env{"HOME": filepath.Join(base, "none")}), "")
	env["LOOMUX_BACKEND"] = "tmux"
	_, err := dispatch.SelectBackend(env)
	errorWith(t, err, "LOOMUX_BACKEND='tmux'")
}

// test_own_ids_name_this_process_terminal
func TestOwnIDsNameThisProcessTerminal(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		want(t, h.p.OwnIDs().Value(h.p.IDKeys()[0]), h.caller)
		os.Unsetenv(h.p.PaneEnv())
		want(t, h.p.OwnIDs().Len(), 0)
	})
}

// test_own_workspace_is_the_callers_and_outside_a_terminal_needs_workspace
func TestOwnWorkspaceIsTheCallersAndOutsideATerminalNeedsWorkspace(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		got, err := h.p.OwnWorkspace()
		if err != nil || got != h.workspace {
			t.Fatal(got, err)
		}
		os.Unsetenv(h.p.PaneEnv())
		_, err = h.p.OwnWorkspace()
		errorWith(t, err, "pass --workspace")
	})
}

// test_resolve_workspace_takes_an_id_or_a_label_and_refuses_an_unknown_one
func TestResolveWorkspaceTakesAnIDOrALabelAndRefusesAnUnknownOne(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		for target, expected := range map[string]string{h.workspace: h.workspace, "other": h.otherWS} {
			if got, err := h.p.ResolveWorkspace(target); err != nil || got != expected {
				t.Fatal(target, got, err)
			}
		}
		_, err := h.p.ResolveWorkspace("nope")
		errorWith(t, err, "'nope' (an ID or a label: ")
		contains(t, err.Error(), "no ")
	})
}

// test_pick_workspace_refuses_a_label_several_workspaces_share
func TestPickWorkspaceRefusesALabelSeveralWorkspacesShare(t *testing.T) {
	rows, _ := jsonvalue.DecodeString(`[{"id": "a", "label": "dup"}, {"id": "b", "label": "dup"}, {"id": "dup2", "label": "x"}]`)
	if got, err := provider.PickWorkspace(rows, "b", "id", "Rex session", "rex ls"); err != nil || got != "b" {
		t.Fatal(got, err)
	}
	_, err := provider.PickWorkspace(rows, "dup", "id", "Rex session", "rex ls")
	errorWith(t, err, "'dup' labels more than one Rex session (a, b): pass")
}

func opened(calls [][]string) [][]string {
	var rows [][]string
	for _, row := range calls {
		if len(row) >= 2 && ((row[0] == "window" && row[1] == "new") || (row[0] == "tab" && row[1] == "create")) {
			rows = append(rows, row)
		}
	}
	return rows
}

func joined(row []string) string { return strings.Join(row, " ") }

// test_open_pane_runs_the_command_with_its_env_in_a_labeled_unfocused_pane
func TestOpenPaneRunsTheCommandWithItsEnvInALabeledUnfocusedPane(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		ids := h.open("", "opened", "")
		pane := h.paneOf(ids)
		for _, key := range h.p.IDKeys() {
			if !ids.Has(key) {
				t.Fatal("no", key, jsonvalue.Dump(ids))
			}
		}
		h.waitFor("the program's output", func() bool { return strings.Contains(h.output(pane), "hello opened") })
		workspace := h.workspace
		panes, err := h.p.ListPanes(&workspace)
		if err != nil {
			t.Fatal(err)
		}
		labeled := false
		for _, row := range panes {
			labeled = labeled || (row.Label != nil && *row.Label == "job-probe")
		}
		made := opened(h.calls())
		if !labeled || len(made) == 0 || !(strings.Contains(joined(made[0]), "--focus=false") ||
			strings.Contains(joined(made[0]), "--no-focus")) {
			t.Fatal(labeled, made)
		}
	})
}
