package dispatch

// test_mux_launchers.py: no choice, the records' backend, the Herdr pass-through and the missing pieces.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// test_no_choice_stops_what_needs_a_backend (its lane and lane-heavy lines: cmd/loomux's launcher test)
func TestNoChoiceStopsWhatNeedsABackend(t *testing.T) {
	l := newLaunchers(t)
	config := l.config()
	want(t, l.backend(), obj{"backend": nil, "reason": nil, "config": config})
	done := l.run("loomux", []string{"backend"}, "", "")
	want(t, []any{done.code, done.stderr, done.stdout[:len("none (no backend chosen")]},
		[]any{0, "", "none (no backend chosen"})
	for _, test := range []struct {
		tool string
		args []string
	}{{"loomux-job", []string{"run", "build", "--", "true"}},
		{"loomux-service", []string{"start", "web", "--cwd", ".", "--", "true"}}, {"loomux-job", nil},
		{"loomux-service", []string{"list", "--machine", "box"}}, {"loomux-job", []string{"wait"}},
		{"loomux-job", []string{"frobnicate"}}} {
		done := l.run(test.tool, test.args, "", "")
		want(t, []any{done.code, done.stdout}, []any{2, ""})
		has(t, done.stderr, test.tool+": no backend chosen")
		has(t, done.stderr, "run `loomux backend set rex|herdr` on this machine")
		has(t, done.stderr, config)
	}
	for _, tool := range []string{"loomux-job", "loomux-service"} {
		done := l.run(tool, []string{"--help"}, "", "")
		want(t, done.code, 0)
		has(t, done.stdout, "LOOMUX_BACKEND=rex "+tool+" --help, LOOMUX_BACKEND=herdr "+tool+" --help")
	}
	start := []string{"start", "web", "--cwd", ".", "--", "true"}
	for _, env := range []string{"REX_BLOCK=block:1", "LOOMUX_BACKEND=rex"} {
		done := l.run("loomux-service", start, "", "", env)
		want(t, []any{done.code, done.stdout, done.stderr}, []any{0,
			"rex service ['start', 'web', '--cwd', '.', '--', 'true']\n", ""})
	}
	want(t, l.run("loomux", []string{"backend", "set", "herdr"}, "", "").code, 0)
	done = l.run("loomux-service", start, "", "")
	want(t, []any{done.code, lines(done.stdout)[0]}, []any{0, "tool=herdr-service"})
}

// test_no_choice_runs_record_keyed_jobs_and_services_on_their_records_backend
func TestNoChoiceRunsRecordKeyedJobsAndServicesOnTheirRecordsBackend(t *testing.T) {
	l := newLaunchers(t)
	done := l.run("loomux-job", []string{"status", "--json"}, "", "")
	var listed obj
	json.Unmarshal([]byte(done.stdout), &listed)
	want(t, []any{done.code, listed}, []any{0, obj{"jobs": []any{}}})
	has(t, done.stderr, "loomux-job: nothing recorded here; no backend chosen")
	done = l.run("loomux-service", []string{"list"}, "", "")
	want(t, []any{done.code, done.stdout}, []any{0, ""})
	done = l.run("loomux-job", []string{"log", "build"}, "", "")
	want(t, []any{done.code, done.stdout}, []any{2, ""})
	has(t, done.stderr, "build is recorded under neither backend, and no backend chosen")
	os.MkdirAll(filepath.Join(l.home, ".local/state/loomux-job"), 0o755)
	os.WriteFile(filepath.Join(l.home, ".local/state/loomux-job/escape.json"), []byte("{}\n"), 0o644)
	done = l.run("loomux-job", []string{"log", "../escape"}, "", "")
	want(t, done.code, 2)
	has(t, done.stderr, "../escape is recorded under neither backend")
	l.record("loomux-job", "rex", "build")
	l.record("herdr-service", "web")
	for _, test := range []struct {
		tool     string
		args     []string
		expected []string
	}{
		{"loomux-job", []string{"status"}, []string{"rex job ['status']"}},
		{"loomux-job", []string{"log", "build", "--lines", "5"}, []string{"rex job ['log', 'build', '--lines', '5']"}},
		{"loomux-job", []string{"wait", "build", "--timeout-min", "1", "--foreground"},
			[]string{"rex job ['wait', 'build', '--timeout-min', '1', '--foreground']"}},
		{"loomux-job", []string{"stop", "build"}, []string{"rex job ['stop', 'build']"}},
		{"loomux-job", []string{"clean"}, []string{"rex job ['clean']"}},
		{"loomux-service", []string{"list"}, []string{"tool=herdr-service", "arg=list"}},
		{"loomux-service", []string{"stop", "web"}, []string{"tool=herdr-service", "arg=stop", "arg=web"}},
		{"loomux-service", []string{"restart", "web", "--workspace", "w2"},
			[]string{"tool=herdr-service", "arg=restart", "arg=web", "arg=--workspace", "arg=w2"}},
	} {
		done := l.run(test.tool, test.args, "", "")
		want(t, []any{done.code, lines(done.stdout), done.stderr}, []any{0, test.expected, ""})
	}
	l.record("loomux-job", "herdr", "build")
	l.record("loomux-job", "herdr", "test")
	l.record("loomux-job", "rex", "lint")
	for _, test := range []struct {
		args    []string
		message string
	}{{[]string{"stop", "build"}, "build is recorded under both rex and herdr"},
		{[]string{"stop", "test", "lint"}, "the records are on different backends (test: herdr, lint: rex)"},
		{[]string{"status"}, "records under both rex and herdr"},
		{[]string{"run", "test", "--", "true"}, "loomux-job: no backend chosen"}} {
		done := l.run("loomux-job", test.args, "", "")
		want(t, []any{done.code, done.stdout}, []any{2, ""})
		has(t, done.stderr, test.message)
		has(t, done.stderr, "loomux backend set rex|herdr")
	}
	want(t, lines(l.run("loomux-job", []string{"log", "test"}, "", "").stdout),
		[]string{"tool=herdr-job", "arg=log", "arg=test"})
	want(t, l.run("loomux-job", []string{"stop", "build"}, "", "", "LOOMUX_BACKEND=rex").stdout,
		"rex job ['stop', 'build']\n")
}

// test_herdr_backend_passes_everything_through
func TestHerdrBackendPassesEverythingThrough(t *testing.T) {
	l := newLaunchers(t)
	for name, tool := range map[string]string{"loomux-service": "herdr-service", "loomux-job": "herdr-job"} {
		done := l.run(name, []string{"start", "a b", "", "--json"}, "", "", "HERDR_ENV=1", "FAKE_STATUS=7")
		want(t, []any{done.code, lines(done.stdout), done.stderr}, []any{7, []string{"tool=" + tool, "arg=start",
			"arg=a b", "arg=", "arg=--json"}, ""})
	}
	done := l.run("loomux-service", []string{"send"}, "", "brief text", "FAKE_STDIN=1", "LOOMUX_BACKEND=herdr")
	has(t, done.stdout, "stdin=brief text")
}

// test_neutral_env_names_reach_herdr_unchanged
func TestNeutralEnvNamesReachHerdrUnchanged(t *testing.T) {
	l := newLaunchers(t)
	done := l.run("loomux-service", []string{"status"}, "", "", "LOOMUX_SERVICE_MACHINE=box2", "LOOMUX_CALL_S=4",
		"LANE_=ignored", "LOOMUX_JOB_STOP_S=2", "LOOMUX_BACKEND=herdr")
	want(t, done.code, 0)
	var env []string
	for _, line := range lines(done.stdout) {
		if len(line) > 4 && line[:4] == "env=" {
			env = append(env, line)
		}
	}
	want(t, env, []string{"env=LOOMUX_CALL_S=4", "env=LOOMUX_JOB_STOP_S=2", "env=LOOMUX_SERVICE_MACHINE=box2"})
	want(t, done.stderr, "")
}

// test_herdr_tool_next_to_the_launcher_wins_over_path
func TestHerdrToolNextToTheLauncherWinsOverPath(t *testing.T) {
	l := newLaunchers(t)
	installed := filepath.Join(l.tmp, "installed/bin")
	os.MkdirAll(installed, 0o755)
	os.WriteFile(filepath.Join(installed, "herdr-service"), []byte("#!/bin/sh\necho sibling\n"), 0o755)
	want(t, l.run("loomux-service", nil, installed, "", "LOOMUX_BACKEND=herdr").stdout, "sibling\n")
}

// test_missing_pieces_fail_clearly (the Python packaging cases, a package or module missing, have no Go form)
func TestMissingPiecesFailClearly(t *testing.T) {
	l := newLaunchers(t)
	os.Remove(filepath.Join(l.herdrBin, "herdr-service"))
	done := l.run("loomux-service", []string{"list"}, "", "", "LOOMUX_BACKEND=herdr")
	want(t, done.code, 127)
	has(t, done.stderr, "herdr-service not found: sync the herdr component")
	done = l.run("lanes", nil, "", "")
	want(t, done.code, 2)
	has(t, done.stderr, "unknown launcher name 'lanes'")
}

// test_a_tool_without_a_herdr_backend_exits_69
func TestAToolWithoutAHerdrBackendExits69(t *testing.T) {
	tools["rex-only"] = ""
	t.Cleanup(func() { delete(tools, "rex-only") })
	var out, errs bytes.Buffer
	code := Main("rex-only", []string{"status"}, Deps{Stdout: &out, Stderr: &errs, Env: map[string]string{
		"LOOMUX_BACKEND": "herdr", "HOME": t.TempDir()}, Here: "/nonexistent"})
	want(t, []any{code, out.String()}, []any{69, ""})
	has(t, errs.String(), "rex-only: rex-only has no Herdr backend (Rex only; backend herdr: LOOMUX_BACKEND)")
}

// test_mux_job_runs_herdr_job_on_herdr (the Rex help: cmd/loomux's launcher test, over the real entries)
func TestMuxJobRunsHerdrJobOnHerdr(t *testing.T) {
	l := newLaunchers(t)
	for _, env := range []string{"LOOMUX_BACKEND=herdr", "HERDR_ENV=1"} {
		done := l.run("loomux-job", []string{"status", "--json"}, "", "", "LOOMUX_JOB_POLL_S=0.5", env)
		want(t, []any{done.code, lines(done.stdout)}, []any{0, []string{"tool=herdr-job", "arg=status", "arg=--json",
			"env=LOOMUX_JOB_POLL_S=0.5"}})
	}
}

// The loomux rename (#310): with no backend chosen, a job or service recorded under the former state directory
// (mux-job, mux-service/rex: started before the switch) still runs on its record's backend, before and after new
// records exist under the loomux directory; a listing finds a backend by its former records too.
func TestNoChoiceFindsRecordsInTheFormerStateDirectoryBesideTheLoomuxOne(t *testing.T) {
	l := newLaunchers(t)
	l.record("mux-job", "herdr", "build")
	l.record("mux-service", "rex", "api")
	done := l.run("loomux-job", []string{"log", "build"}, "", "")
	want(t, []any{done.code, lines(done.stdout), done.stderr}, []any{0, []string{"tool=herdr-job", "arg=log", "arg=build"}, ""})
	done = l.run("loomux-service", []string{"stop", "api"}, "", "")
	want(t, []any{done.code, lines(done.stdout), done.stderr}, []any{0, []string{"rex service ['stop', 'api']"}, ""})
	l.record("loomux-job", "herdr", "lint")
	l.record("loomux-service", "rex", "web")
	done = l.run("loomux-job", []string{"log", "build"}, "", "")
	want(t, []any{done.code, lines(done.stdout), done.stderr}, []any{0, []string{"tool=herdr-job", "arg=log", "arg=build"}, ""})
	done = l.run("loomux-job", []string{"wait", "build", "lint"}, "", "")
	want(t, []any{done.code, lines(done.stdout), done.stderr}, []any{0, []string{"tool=herdr-job", "arg=wait", "arg=build", "arg=lint"}, ""})
	done = l.run("loomux-service", []string{"stop", "api"}, "", "")
	want(t, []any{done.code, lines(done.stdout), done.stderr}, []any{0, []string{"rex service ['stop', 'api']"}, ""})
	l.record("mux-job", "rex", "old")
	done = l.run("loomux-job", []string{"status"}, "", "")
	want(t, done.code, 2)
	has(t, done.stderr, "records under both rex and herdr")
}
