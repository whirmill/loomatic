package provider_test

// test_mux_provider_contract.py: each provider's own window or tab, refusals, moved and reused panes, the server.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func rowsOf(calls [][]string, words ...string) [][]string {
	var found [][]string
	for _, row := range calls {
		if len(row) >= len(words) && reflect.DeepEqual(row[:len(words)], words) {
			found = append(found, row)
		}
	}
	return found
}

func idsOf(t *testing.T, text string) provider.IDs {
	ids := jsonvalue.DecodeObject(text)
	if ids == nil {
		t.Fatal("bad ids", text)
	}
	return ids
}

// test_open_pane_is_each_providers_own_window_or_tab
func TestOpenPaneIsEachProvidersOwnWindowOrTab(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		raw := filepath.Join(h.base, "raw.jsonl")
		t.Setenv("FAKE_REX_RAW_LOG", raw)
		ids := h.open("", "formed", "")
		pane := h.paneOf(ids)
		if h.name == "rex" {
			made := rowsOf(h.calls(), "window", "new")
			want(t, made, [][]string{append([]string{"window", "new", "-s", session, "job-probe", "-c", h.base,
				"--focus=false", "--interactive", "--json", "--env", "MARK=formed", "--"}, programArgv...)})
			want(t, []any{ids.Value("session_id"), ids.Value("block_id")}, []any{session, pane})
			if !ids.Truthy("window_id") {
				t.Fatal("no window_id")
			}
			data, _ := os.ReadFile(raw)
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			for _, line := range lines {
				if !strings.HasPrefix(line, `["--autostart=false"`) {
					t.Fatal("a call without --autostart=false:", line)
				}
			}
			return
		}
		calls := h.calls()
		want(t, rowsOf(calls, "tab", "create"), [][]string{{"tab", "create", "--workspace", "w1", "--label", "job-probe",
			"--cwd", h.base, "--no-focus"}})
		want(t, len(rowsOf(calls, "pane", "rename", pane, "job-probe")), 1)
		typed := rowsOf(calls, "pane", "run")
		want(t, len(typed), 1)
		words, _ := shared.Split(typed[0][3], false)
		want(t, words, append([]string{"exec", "env", "MARK=formed"}, programArgv...))
		row := h.row(pane)
		want(t, ids.Value("pane_pid"), int64(row["pid"].(float64)))
		want(t, []any{ids.Value("workspace_id"), ids.Value("tab_id")}, []any{"w1", row["tab_id"]})
	})
}

// test_open_workspace_is_each_providers_own_session_or_workspace
func TestOpenWorkspaceIsEachProvidersOwnSessionOrWorkspace(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		ids, err := h.p.OpenWorkspace("services", "svc-probe", h.base, programArgv,
			[]provider.KV{{Key: "MARK", Value: "spaced"}})
		if err != nil {
			t.Fatal(err)
		}
		calls := h.calls()
		if h.name == "rex" {
			want(t, rowsOf(calls, "new"), [][]string{append([]string{"new", "services", "--window", "svc-probe", "-c",
				h.base, "--interactive", "--json", "--env", "MARK=spaced", "--"}, programArgv...)})
			want(t, len(rowsOf(calls, "window", "new")), 0)
			return
		}
		want(t, rowsOf(calls, "workspace", "create"), [][]string{{"workspace", "create", "--label", "services", "--cwd",
			h.base, "--no-focus"}})
		workspace := jsonvalue.Str(ids.Value("workspace_id"))
		created := rowsOf(calls, "tab", "create")
		if len(created) == 0 || !reflect.DeepEqual(created[0][:4], []string{"tab", "create", "--workspace", workspace}) {
			t.Fatal(created)
		}
		closed := rowsOf(calls, "pane", "close")
		if len(closed) != 1 || closed[0][2] == h.paneOf(ids) {
			t.Fatal("not the idle shell closed:", closed)
		}
	})
}

// test_a_herdr_pane_that_cannot_run_its_command_is_closed_and_refused
func TestAHerdrPaneThatCannotRunItsCommandIsClosedAndRefused(t *testing.T) {
	for refusal, message := range map[string]string{"refuse_run": "command_too_long",
		"no_pid": "names no shell for w1:p3"} {
		t.Run(refusal, func(t *testing.T) {
			h := newHarness(t, "herdr")
			h.edit(func(state map[string]any) { state[refusal] = true })
			_, err := h.p.OpenPane(h.workspace, "job-probe", h.base, programArgv, nil)
			errorWith(t, err, message)
			want(t, rowsOf(h.calls(), "pane", "close"), [][]string{{"pane", "close", "w1:p3"}})
			if h.row("w1:p3") != nil {
				t.Fatal("the pane stayed")
			}
		})
	}
}

// test_a_moved_herdr_pane_is_found_by_its_label_and_shell_and_a_reused_id_is_not_the_programs
func TestAMovedHerdrPaneIsFoundByItsLabelAndShellAndAReusedIDIsNotThePrograms(t *testing.T) {
	h := newHarness(t, "herdr")
	ids := h.open("", "m1", "")
	pane := h.paneOf(ids)
	shell, _ := jsonvalue.Int(ids.Value("pane_pid"))
	move := func(id, tab, workspace string, alias bool) {
		h.edit(func(state map[string]any) {
			panes := state["panes"].(map[string]any)
			for key, row := range panes {
				if pid, _ := row.(map[string]any)["pid"].(float64); int64(pid) == shell {
					moved := row.(map[string]any)
					moved["tab_id"], moved["workspace_id"] = tab, workspace
					delete(panes, key)
					panes[id] = moved
					break
				}
			}
			if alias {
				state["aliases"] = map[string]any{pane: id}
			}
		})
	}
	locate := func() provider.IDs {
		found, err := h.p.Locate(ids, "job-probe")
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	move("w1:p9", "w1:t9", "w1", false)
	expected := ids.Copy()
	expected.Set("pane_id", "w1:p9")
	expected.Set("tab_id", "w1:t9")
	expected.Set("workspace_id", "w1")
	want(t, jsonvalue.Dump(locate()), jsonvalue.Dump(expected))
	h.p.SidebarStatus(ids, "job-probe", "loomatic:mux-job", "working", "x: sh running", provider.StatusOptions{})
	metadata := h.load()["metadata"].([]any)
	want(t, metadata[len(metadata)-1].([]any)[:2], []any{"w1:p9", "--source"})
	h.edit(func(state map[string]any) {
		panes := state["panes"].(map[string]any)
		copied := map[string]any{}
		for key, value := range panes["w1:p9"].(map[string]any) {
			copied[key] = value
		}
		copied["pid"] = 1
		panes["w1:p10"] = copied
	})
	want(t, h.paneOf(locate()), "w1:p9")
	h.edit(func(state map[string]any) { delete(state["panes"].(map[string]any), "w1:p10") })
	move("w2:p1", "w2:t1", "w2", true)
	found := locate()
	if found == nil {
		t.Fatal("the moved pane is lost")
	}
	want(t, []any{found.Value("pane_id"), found.Value("tab_id"), found.Value("workspace_id")},
		[]any{"w2:p1", "w2:t1", "w2"})
	h.edit(func(state map[string]any) { delete(state, "aliases") })
	original := h.row("w2:p1")
	h.edit(func(state map[string]any) { delete(state["panes"].(map[string]any), "w2:p1") })
	for _, change := range []map[string]any{{"label": "user-editor"}, {"pid": 1}} {
		h.edit(func(state map[string]any) {
			row := map[string]any{}
			for key, value := range original {
				row[key] = value
			}
			for key, value := range change {
				row[key] = value
			}
			row["workspace_id"], row["tab_id"] = "w1", "w1:t2"
			state["panes"].(map[string]any)[pane] = row
		})
		if locate() != nil {
			t.Fatalf("%v: another pane taken for the program's", change)
		}
	}
}
