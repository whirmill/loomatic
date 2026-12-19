package provider_test

// test_mux_provider_contract.py: instances, the server, liveness, listings, workspaces, busy, close, describe.

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

func (h *harness) movePane(from, to string) {
	h.edit(func(state map[string]any) {
		panes := state["panes"].(map[string]any)
		panes[to] = panes[from]
		delete(panes, from)
	})
}

// test_a_reused_pane_id_is_a_new_instance
func TestAReusedPaneIDIsANewInstance(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		t.Setenv("HERDR_SOCKET_PATH", filepath.Join(h.base, "herdr.sock"))
		server, err := h.p.ServerID()
		again, _ := h.p.ServerID()
		if err != nil || server == "" || again != server {
			t.Fatal(server, again, err)
		}
		instance := func(pane string) string {
			found, err := h.p.PaneInstance(pane)
			if err != nil {
				t.Fatal(err)
			}
			return found
		}
		pane := h.paneOf(h.open("", "m1", ""))
		first := instance(pane)
		if first == "" || instance(pane) != first {
			t.Fatal("no stable instance", first)
		}
		other := h.paneOf(h.open("job-other", "m2", ""))
		second := instance(other)
		if second == "" || second == first || instance(h.gonePane) != "" {
			t.Fatal(first, second)
		}
		switch h.name {
		case "rex":
			h.p.ClosePane(pane)
			if instance(pane) != "" || instance(other) != second {
				t.Fatal("a closed block keeps an instance")
			}
			return
		case "herdr":
			h.movePane(pane, "w1:p9")
			if instance("w1:p9") != first || instance(pane) != "" {
				t.Fatal("a moved pane changed its instance")
			}
			h.movePane(other, pane)
		default:
			moved := h.fake.Move(pane)
			if instance(moved) != first || instance(pane) != "" {
				t.Fatal("a moved pane changed its instance")
			}
			h.fake.Reuse(pane, "job-probe", h.workspace)
		}
		if got := instance(pane); got == "" || got == first {
			t.Fatal("a reused ID kept the instance", got)
		}
	})
}

// test_server_id_names_the_server_and_refuses_when_it_cannot_tell
func TestServerIDNamesTheServerAndRefusesWhenItCannotTell(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		if h.name == "rex" {
			want(t, must(h.p.ServerID()), "host_id:fake-host-1")
			h.edit(func(state map[string]any) { state["no_host_id"], state["instance_id"] = true, "run-2" })
			want(t, must(h.p.ServerID()), "instance_id:run-2")
			h.edit(func(state map[string]any) { state["instance_id"] = "" })
			_, err := h.p.ServerID()
			errorWith(t, err, "names no host_id or instance_id")
			return
		}
		os.Symlink(h.base, filepath.Join(h.base, "link"))
		t.Setenv("HERDR_SOCKET_PATH", filepath.Join(h.base, "link", "herdr.sock"))
		resolved, _ := filepath.EvalSymlinks(h.base)
		want(t, must(h.p.ServerID()), filepath.Join(resolved, "herdr.sock"))
		os.Unsetenv("HERDR_SOCKET_PATH")
		t.Setenv("HOME", h.base)
		_, err := h.p.ServerID()
		errorWith(t, err, "no session socket")
	})
}

// test_the_herdr_server_is_the_default_socket_without_the_event_module (the provider's half; the lane engine's
// backend is the engine lane's)
func TestTheHerdrServerIsTheDefaultSocketWithoutTheEventModule(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	os.Unsetenv("HERDR_SOCKET_PATH")
	t.Setenv("HERDR_SOCKET_PATH", "")
	os.Unsetenv("HERDR_SOCKET_PATH")
	t.Setenv("HOME", home)
	p := provider.New("herdr", "loomux-job")
	_, err := p.ServerID()
	errorWith(t, err, "HERDR_SOCKET_PATH is unset and there is no ~/.config/herdr/herdr.sock")
	socket := filepath.Join(home, ".config/herdr/herdr.sock")
	os.MkdirAll(filepath.Dir(socket), 0o755)
	os.WriteFile(socket, nil, 0o644)
	want(t, must(p.ServerID()), socket)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "named.sock"))
	want(t, must(p.ServerID()), filepath.Join(home, "named.sock"))
}

func must(value string, err error) string {
	if err != nil {
		panic(err)
	}
	return value
}

func alive(t *testing.T, p provider.Provider, pane string) bool {
	found, err := p.PaneAlive(pane)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// test_a_pane_in_another_workspace_than_the_callers_is_alive_read_and_closed
func TestAPaneInAnotherWorkspaceThanTheCallersIsAliveReadAndClosed(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("job-there", "far", h.otherWS))
		if !alive(t, h.p, pane) {
			t.Fatal("not alive")
		}
		if h.name != "fake" {
			h.waitFor("the program's output there", func() bool {
				text, _ := h.p.Capture(pane, 0)
				return contains2(text, "hello far")
			})
		}
		want(t, must(h.p.OwnWorkspace()), h.workspace)
		h.p.ClosePane(pane)
		if alive(t, h.p, pane) {
			t.Fatal("alive once closed")
		}
	})
}

// test_locate_finds_an_open_pane_and_none_once_it_is_gone
func TestLocateFindsAnOpenPaneAndNoneOnceItIsGone(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		ids := h.open("", "m1", "")
		found, err := h.p.Locate(ids, "job-probe")
		if err != nil || found == nil || h.paneOf(found) != h.paneOf(ids) {
			t.Fatal(found, err)
		}
		h.p.ClosePane(h.paneOf(ids))
		if found, _ := h.p.Locate(ids, "job-probe"); found != nil {
			t.Fatal("a closed pane located")
		}
	})
}

// test_pane_alive_is_true_for_an_open_pane_and_false_once_closed
func TestPaneAliveIsTrueForAnOpenPaneAndFalseOnceClosed(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("", "m1", ""))
		if !alive(t, h.p, pane) {
			t.Fatal("not alive")
		}
		h.p.ClosePane(pane)
		if alive(t, h.p, pane) {
			t.Fatal("alive")
		}
	})
}

func labels(t *testing.T, p provider.Provider, workspace *string) map[string]provider.Pane {
	rows, err := p.ListPanes(workspace)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]provider.Pane{}
	for _, row := range rows {
		if row.Label != nil {
			found[*row.Label] = row
		}
	}
	return found
}

// test_list_panes_lists_the_opened_panes_with_their_labels
func TestListPanesListsTheOpenedPanesWithTheirLabels(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		h.open("job-one", "m1", "")
		h.open("job-two", "m1", "")
		rows := labels(t, h.p, &h.workspace)
		if _, ok := rows["job-one"]; !ok {
			t.Fatal(rows)
		}
		if _, ok := rows["job-two"]; !ok {
			t.Fatal(rows)
		}
	})
}

// test_list_panes_lists_one_workspace_or_with_none_every_workspace
func TestListPanesListsOneWorkspaceOrWithNoneEveryWorkspace(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		here := h.paneOf(h.open("job-here", "m1", ""))
		there := h.paneOf(h.open("job-there", "m1", h.otherWS))
		rows := labels(t, h.p, &h.workspace)
		if _, ok := rows["job-there"]; ok {
			t.Fatal("another workspace's pane listed")
		}
		want(t, []string{rows["job-here"].PaneID, rows["job-here"].WorkspaceID}, []string{here, h.workspace})
		rows = labels(t, h.p, nil)
		want(t, []string{rows["job-here"].PaneID, rows["job-here"].WorkspaceID}, []string{here, h.workspace})
		want(t, []string{rows["job-there"].PaneID, rows["job-there"].WorkspaceID}, []string{there, h.otherWS})
	})
}

// test_workspaces_lists_every_workspace_with_its_label
func TestWorkspacesListsEveryWorkspaceWithItsLabel(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		listed, err := h.p.Workspaces()
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for _, row := range listed {
			found[row.ID] = row.Label
		}
		want(t, []string{found[h.workspace], found[h.otherWS]}, []string{"work", "other"})
	})
}

// test_open_pane_in_a_workspace_that_is_gone_is_the_workspace_gone_error
func TestOpenPaneInAWorkspaceThatIsGoneIsTheWorkspaceGoneError(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		gone := map[string]string{"rex": "session:99-gone"}[h.name]
		if gone == "" {
			gone = "w9"
		}
		_, err := h.p.OpenPane(gone, "svc-probe", h.base, programArgv, nil)
		code, _ := provider.CodeOf(err)
		want(t, code, provider.WorkspaceGone)
	})
}

// test_open_workspace_opens_a_labeled_workspace_whose_one_pane_runs_the_command
func TestOpenWorkspaceOpensALabeledWorkspaceWhoseOnePaneRunsTheCommand(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		ids, err := h.p.OpenWorkspace("services", "svc-probe", h.base, programArgv,
			[]provider.KV{{Key: "MARK", Value: "spaced"}})
		if err != nil {
			t.Fatal(err)
		}
		keys := h.p.IDKeys()
		workspace, pane := pyjson.Str(ids.Value(keys[len(keys)-1])), h.paneOf(ids)
		if workspace == h.workspace || workspace == h.otherWS {
			t.Fatal("not a new workspace", workspace)
		}
		listed, _ := h.p.Workspaces()
		label := ""
		for _, row := range listed {
			if row.ID == workspace {
				label = row.Label
			}
		}
		want(t, label, "services")
		rows, _ := h.p.ListPanes(&workspace)
		want(t, len(rows), 1)
		want(t, []string{*rows[0].Label, rows[0].PaneID}, []string{"svc-probe", pane})
		if h.name != "fake" {
			h.waitFor("the program's output", func() bool { return contains2(h.output(pane), "hello spaced") })
		}
	})
}

// busyProgram is a program whose child holds the foreground.
var busyArgv = []string{"sh", "-c", "sleep 60; true"}

// test_pane_busy_while_a_program_holds_its_foreground_not_once_it_ended_or_gone
func TestPaneBusyWhileAProgramHoldsItsForegroundNotOnceItEndedOrGone(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		ids, err := h.p.OpenPane(h.workspace, "svc-busy", h.base, busyArgv, nil)
		if err != nil {
			t.Fatal(err)
		}
		pane := h.paneOf(ids)
		busy := func() bool { found, _ := h.p.PaneBusy(pane); return found }
		h.waitFor("the program in the foreground", busy)
		pid := int(h.row(pane)["pid"].(float64))
		syscall.Kill(-pid, syscall.SIGKILL)
		h.waitFor("the foreground freed", func() bool { return !busy() })
		if found, _ := h.p.PaneBusy(h.gonePane); found {
			t.Fatal("a gone pane busy")
		}
	})
}

// test_the_fake_pane_busy_is_what_the_suite_set
func TestTheFakePaneBusyIsWhatTheSuiteSet(t *testing.T) {
	fake := fakes.New()
	pane := fake.AddPane("svc-busy", "w1", func(p *fakes.Pane) { p.Busy = true })
	busy := func(id string) bool { found, _ := fake.PaneBusy(id); return found }
	if !busy(pane) {
		t.Fatal("not busy")
	}
	fake.Panes[pane].Busy = false
	if busy(pane) || busy("w9:p9") {
		t.Fatal("busy")
	}
}

// test_close_pane_closes_it_and_a_gone_pane_is_no_error
func TestClosePaneClosesItAndAGonePaneIsNoError(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("", "m1", ""))
		if err := h.p.ClosePane(pane); err != nil || alive(t, h.p, pane) {
			t.Fatal(err)
		}
		if err := h.p.ClosePane(pane); err != nil {
			t.Fatal("closing a gone pane:", err)
		}
	})
}

// test_describe_names_the_workspace_and_the_pane
func TestDescribeNamesTheWorkspaceAndThePane(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		workspace, label := h.p.Describe(h.caller)
		want(t, []string{workspace, label}, []string{"work", "coord"})
		workspace, label = h.p.Describe(h.gonePane)
		want(t, []string{workspace, label}, []string{"", ""})
	})
}

// test_describe_finds_a_pane_in_another_workspace_than_the_callers
func TestDescribeFindsAPaneInAnotherWorkspaceThanTheCallers(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("job-there", "m1", h.otherWS))
		workspace, _ := h.p.Describe(pane)
		want(t, workspace, "other")
	})
}

// test_a_gone_pane_is_the_providers_error_for_input_and_screen
func TestAGonePaneIsTheProvidersErrorForInputAndScreen(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		_, captured := h.p.Capture(h.gonePane, 0)
		for _, err := range []error{h.p.SendText(h.gonePane, "x"), h.p.SendKeys(h.gonePane, "enter"), captured} {
			if err == nil {
				t.Fatal("no error for a gone pane")
			}
		}
	})
}

func contains2(text, part string) bool { return strings.Contains(text, part) }

// The Herdr server's socket path expands ~ and ~/ only, as expanduser() does: ~name is no path in this home (review
// A9 of PR #323).
func TestTheHerdrServerSocketExpandsOnlyThisHomesTilde(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	cwd, _ := os.Getwd()
	cwd, _ = filepath.EvalSymlinks(cwd)
	p := provider.New("herdr", "loomux-job")
	for socket, expected := range map[string]string{
		"~/herdr.sock":                      filepath.Join(home, "herdr.sock"),
		"~no-such-user-loomatic/herdr.sock": filepath.Join(cwd, "~no-such-user-loomatic", "herdr.sock"),
	} {
		t.Setenv("HERDR_SOCKET_PATH", socket)
		want(t, must(p.ServerID()), expected)
	}
}
