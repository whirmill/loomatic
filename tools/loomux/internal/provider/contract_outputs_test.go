package provider_test

// test_mux_provider_contract.py: notices, sidebar status, presentation, child environment, machines.

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/pty"
)

var osc7501 = regexp.MustCompile("\x1b\\]7501;([^\x1b\x07]*)(?:\x1b\\\\|\x07)")

// captured is what the provider writes to its terminal (stdout) during fn.
func captured(fn func()) string {
	var out bytes.Buffer
	provider.SetStdout(&out)
	defer provider.SetStdout(os.Stdout)
	fn()
	return out.String()
}

// terminal is a pseudo-terminal named by LOOMUX_NOTICE_TTY, and what it received within wait.
func terminal(t *testing.T) func(wait time.Duration) string {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close(); slave.Close() })
	t.Setenv("LOOMUX_NOTICE_TTY", slave.Name())
	chunks := make(chan string, 16)
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			if n > 0 {
				chunks <- string(buffer[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	return func(wait time.Duration) string {
		select {
		case chunk := <-chunks:
			return chunk
		case <-time.After(wait):
			return ""
		}
	}
}

func pairs(body string) map[string]string {
	found := map[string]string{}
	for _, pair := range strings.Split(body, ":") {
		key, value, _ := strings.Cut(pair, "=")
		found[key] = value
	}
	return found
}

func decoded(text string) string {
	data, _ := base64.StdEncoding.DecodeString(text)
	return string(data)
}

// test_notify_reaches_the_user
func TestNotifyReachesTheUser(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		if h.name == "rex" {
			out := captured(func() { h.p.Notify("Job x done", "x: finished", "done", true, false) })
			want(t, out, "\x1b]9;x: finished\x07")
			read := terminal(t)
			h.p.Notify("loomux-job wait", "first\nlast", "request", false, false)
			want(t, read(5*time.Second), "\x1b]9;loomux-job wait: first last\x07")
			return
		}
		h.p.Notify("Job x done", "x: finished", "done", true, false)
		h.p.Notify("loomux-job wait", "first\nmiddle\nlast", "request", false, false)
		want(t, h.load()["notices"], []any{[]any{"Job x done", "x: finished", "done"},
			[]any{"loomux-job wait", "first … last", "request"}})
	})
}

// test_notify_shortens_a_long_body_unless_asked_for_the_whole
func TestNotifyShortensALongBodyUnlessAskedForTheWhole(t *testing.T) {
	long := strings.Repeat("x", 500)
	each(t, real, func(t *testing.T, h *harness) {
		if h.name == "rex" {
			out := captured(func() {
				for _, whole := range []bool{false, true} {
					h.p.Notify("t", "first\n"+long, "", true, whole)
				}
			})
			parts := strings.Split(out, "\x07")
			if parts[0] != parts[1] || !strings.HasPrefix(parts[0], "\x1b]9;first x") {
				t.Fatalf("%q", out)
			}
			return
		}
		h.p.Notify("t", "first\nmiddle\n"+long, "", false, false)
		h.p.Notify("t", "first\nmiddle\n"+long, "", false, true)
		var bodies []string
		for _, notice := range h.load()["notices"].([]any) {
			bodies = append(bodies, notice.([]any)[1].(string))
		}
		short := []rune("first … " + long)
		want(t, bodies, []string{string(short[:397]) + "...", "first middle " + long})
	})
}

// test_sidebar_status_shows_a_programs_state_beside_its_pane
func TestSidebarStatusShowsAProgramsStateBesideItsPane(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		if h.name == "rex" {
			out := captured(func() {
				h.p.SidebarStatus(jsonvalue.NewObject(), "job-x", "loomatic:mux-job", "working", "x: sh running",
					provider.StatusOptions{Title: "job-x: sh running"})
				h.p.SidebarStatus(jsonvalue.NewObject(), "job-x", "loomatic:mux-job", "clear", "", provider.StatusOptions{})
			})
			var rows [][]string
			var records []map[string]string
			for _, match := range osc7501.FindAllStringSubmatch(out, -1) {
				record := pairs(match[1])
				records = append(records, record)
				rows = append(rows, []string{record["state"], record["app"]})
			}
			want(t, rows, [][]string{{"working", "mux-job"}, {"clear", ""}})
			want(t, decoded(records[0]["msg"]), "x: sh running")
			return
		}
		ids := h.open("job-x", "m1", "")
		h.p.SidebarStatus(ids, "job-x", "loomatic:mux-job", "working", "x: sh running",
			provider.StatusOptions{Title: "job-x: sh running"})
		caller := jsonvalue.NewObject("pane_id", herdrCaller)
		h.p.SidebarStatus(caller, "", "lane-heavy", "working", "queued",
			provider.StatusOptions{Record: "lane-heavy-1", Badge: "heavy: queued"})
		h.p.SidebarStatus(caller, "", "lane-heavy", "clear", "", provider.StatusOptions{Record: "lane-heavy-1"})
		pane := h.paneOf(ids)
		want(t, h.load()["metadata"], []any{
			[]any{pane, "--source", "loomatic:mux-job", "--title", "job-x: sh running"},
			[]any{herdrCaller, "--source", "lane-heavy", "--title", "queued", "--state-label", "working=heavy: queued"},
			[]any{herdrCaller, "--source", "lane-heavy", "--clear-title", "--clear-state-labels"}})
	})
}

// test_sidebar_status_child_record_goes_to_the_rex_callers_terminal
func TestSidebarStatusChildRecordGoesToTheRexCallersTerminal(t *testing.T) {
	h := newHarness(t, "rex")
	read := terminal(t)
	caller := jsonvalue.NewObject("block_id", rexCaller)
	h.p.SidebarStatus(caller, "", "lane-heavy", "working", "queued",
		provider.StatusOptions{Record: "lane-heavy-7", Badge: "heavy: queued"})
	found := osc7501.FindStringSubmatch(read(5 * time.Second))
	if found == nil {
		t.Fatal("no record on the caller's terminal")
	}
	record := pairs(found[1])
	want(t, []string{record["state"], record["app"], record["id"]}, []string{"working", "lane-heavy", "lane-heavy-7"})
	want(t, decoded(record["msg"]), "queued")
	t.Setenv("HERDR_ENV", "1")
	h.p.SidebarStatus(caller, "", "lane-heavy", "clear", "", provider.StatusOptions{Record: "lane-heavy-7"})
	if more := read(300 * time.Millisecond); more != "" {
		t.Fatalf("a nested Herdr pane's clear reached the block: %q", more)
	}
}

// test_sidebar_status_never_fails_its_caller
func TestSidebarStatusNeverFailsItsCaller(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		key := h.p.IDKeys()[0]
		h.p.SidebarStatus(jsonvalue.NewObject(key, h.gonePane), "", "lane-heavy", "working", "queued",
			provider.StatusOptions{Record: "r1", Badge: "b"})
		h.p.SidebarStatus(jsonvalue.NewObject(key, h.gonePane, "pane_pid", int64(1)), "job-x", "loomatic:mux-job",
			"clear", "", provider.StatusOptions{})
		t.Setenv("LOOMUX_JOB_HERDR", filepath.Join(h.base, "no-such-herdr"))
		t.Setenv("LOOMUX_JOB_REX", filepath.Join(h.base, "no-such-rex"))
		h.p.SidebarStatus(jsonvalue.NewObject(key, h.caller), "", "lane-heavy", "working", "queued",
			provider.StatusOptions{Record: "r1", Badge: "b"})
	})
}

// test_prepare_notify_keeps_what_a_later_notice_needs
func TestPrepareNotifyKeepsWhatALaterNoticeNeeds(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		os.Unsetenv("LOOMUX_NOTICE_TTY")
		h.p.PrepareNotify()
		if h.name == "rex" {
			if os.Getenv("LOOMUX_NOTICE_TTY") == "" {
				t.Fatal("no terminal remembered")
			}
			t.Setenv("LOOMUX_NOTICE_TTY", "/dev/pts/chosen")
			h.p.PrepareNotify()
			want(t, os.Getenv("LOOMUX_NOTICE_TTY"), "/dev/pts/chosen")
			return
		}
		_, chosen := os.LookupEnv("LOOMUX_NOTICE_TTY")
		_, anchored := os.LookupEnv("LOOMUX_NOTICE_TTY_ANCHOR")
		if chosen || anchored {
			t.Fatal("a Herdr notice remembered a terminal")
		}
	})
}

// test_where_names_the_place_the_label_and_every_id
func TestWhereNamesThePlaceTheLabelAndEveryID(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		ids := h.open("job-where", "m1", "")
		text := h.p.Where("job-where", ids)
		if !strings.Contains(text, "job-where") {
			t.Fatal(text)
		}
		for _, key := range h.p.IDKeys() {
			if !strings.Contains(text, jsonvalue.Str(ids.Value(key))) {
				t.Fatalf("%s not in %q", key, text)
			}
		}
	})
}

// test_read_hint_names_the_listed_pane_and_how_to_read_it
func TestReadHintNamesTheListedPaneAndHowToReadIt(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		h.open("job-read", "m1", h.otherWS)
		row := labels(t, h.p, nil)["job-read"]
		subject, command := h.p.ReadHint(row, h.workspace)
		switch h.name {
		case "rex":
			want(t, []string{subject, command}, []string{"window " + row.WindowID,
				fmt.Sprintf("rex capture -w %s -s %s", row.WindowID, otherSession)})
		case "herdr":
			want(t, []string{subject, command}, []string{"pane " + row.PaneID,
				fmt.Sprintf("herdr pane read %s --source recent", row.PaneID)})
		default:
			if row.PaneID == "" || !strings.Contains(subject, row.PaneID) || !strings.Contains(command, row.PaneID) {
				t.Fatal(subject, command)
			}
		}
	})
}

// test_child_env_names_the_seams_cli
func TestChildEnvNamesTheSeamsCLI(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		env, err := h.p.ChildEnv()
		if err != nil {
			t.Fatal(err)
		}
		variable := map[string]string{"rex": "LOOMUX_JOB_REX", "herdr": "LOOMUX_JOB_HERDR"}[h.name]
		want(t, env, []provider.KV{{Key: variable, Value: filepath.Join(h.bin, h.name)}})
	})
}

// test_list_hosts_lists_the_saved_machines_as_host_records
func TestListHostsListsTheSavedMachinesAsHostRecords(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		listing := h.p.ListHosts(10, nil)
		if listing.Backend != h.name || listing.Status != "listed" || listing.Error != nil {
			t.Fatalf("%+v", listing)
		}
		var rows [][]any
		for _, host := range listing.Hosts {
			rows = append(rows, []any{host.Name, host.ID, host.Enabled, host.SSHTarget, host.Unusable})
			if host.Backend != h.name {
				t.Fatal(host)
			}
		}
		if h.name == "rex" {
			want(t, listing.Command, "rex hosts")
			want(t, rows, [][]any{{"box2", "host:1", true, "me@box2.lan", nil},
				{"web", "host:2", true, nil, "no ssh:// endpoint to drive it over SSH (endpoints: https://web)"}})
			return
		}
		want(t, listing.Command, "herdr machine list")
		want(t, rows, [][]any{{"box2", "m1", true, "me@box2.lan", nil},
			{"bad", "m2", false, nil, "its SSH target is not usable"}})
	})
}
