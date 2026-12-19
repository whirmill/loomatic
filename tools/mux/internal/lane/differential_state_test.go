package lane

// The differential check's cases over seeded records: lane records whose multiplexer cannot be reached, quota
// markers, a routing table, a remote pause, archives.

import (
	"os"
	"path/filepath"
	"testing"
)

// seed writes files under home (relative paths), with their directories.
func seed(t *testing.T, home string, files map[string]string) {
	t.Helper()
	for relative, content := range files {
		path := filepath.Join(home, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const routingTable = `[billing]
metered = "deny"
max_effort = "high"

[roles.writer]
kind = "claude"
effort = "high"

[[roles.review.routes]]
kind = "codex"
model = "gpt-5"
effort = "high"

[[roles.review.routes]]
kind = "claude"
model = "claude-opus-5-5"

[roles.ops]
kind = "codex"
`

func stateDiffCases() []laneDiffCase {
	state := ".local/state/lane/"
	lanes := func(t *testing.T, home string) {
		seed(t, home, map[string]string{
			state + "alpha/.meta/lane.json": `{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "kind": ` +
				`"claude", "cwd": "/tmp", "coordinator": "w1:p0", "coordinator_workspace": "w1", "started": 1.0, ` +
				`"generation": "abcd", "role": "writer", "depth": 1, "branch": "feat/x"}`,
			state + "alpha/.meta/log": "2026-12-01 10:00:00 started tab=w1:t1 pane=w1:p1 kind=claude\n",
			state + "beta/.meta/lane.json": `{"pane_id": "block:9", "tab_id": "win:9", "workspace_id": "session:1", ` +
				`"kind": "codex", "cwd": "/tmp", "coordinator": "block:0", "started": 2.0, "generation": "ef01", ` +
				`"backend": "rex", "route": {"index": 2, "of": 2, "skipped": [{"route": {"role": "review", "kind": ` +
				`"codex"}, "reason": "quota marker codex"}]}, "role": "review"}`,
			"result.md": "work\nRESULT: done\n",
		})
	}
	quota := func(t *testing.T, home string) {
		seed(t, home, map[string]string{
			state + ".quota/codex-gpt-5-x.json": `{"key": "codex/gpt-5", "until": 4102444800.0, "set": 1.0, ` +
				`"source": "manual", "by": "test"}`,
			state + ".quota/claude-y.json": `{"key": "claude", "until": null, "set": 1.0, "source": "manual"}`,
			state + ".quota/pi-old.json":   `{"key": "pi/a/b", "until": 1.0, "set": 0.5}`,
		})
	}
	routing := func(t *testing.T, home string) {
		seed(t, home, map[string]string{".config/mux/routing.toml": routingTable})
	}
	pause := func(t *testing.T, home string) {
		seed(t, home, map[string]string{state + ".remote-pause/pause.json": `{"reason": "cutover", "machine": ` +
			`"mac", "pane": "w1:p0", "lane": null, "time": "2026-12-18T10:00:00+01:00"}`})
	}
	badPause := func(t *testing.T, home string) {
		seed(t, home, map[string]string{state + ".remote-pause/pause.json": "[1, 2]"})
	}
	archives := func(t *testing.T, home string) {
		seed(t, home, map[string]string{state + ".archive/old-1234/.meta/lane.json": `{"pane_id": "w1:p5"}`})
		old := filepath.Join(home, state, ".archive/old-1234")
		stamp := mustTime(t, "2026-01-01T00:00:00Z")
		os.Chtimes(old, stamp, stamp)
	}
	var cases []laneDiffCase
	add := func(name, backend string, setup func(*testing.T, string), args ...string) {
		cases = append(cases, laneDiffCase{name: name, args: args, backend: backend, setup: setup})
	}
	add("status-records-none", "", lanes, "status", "--all")
	add("status-records-json-none", "", lanes, "status", "--all", "--json")
	add("status-records-herdr", "herdr", lanes, "status", "--all")
	add("result-recorded-none", "", lanes, "result", "alpha")
	add("result-file", "", lanes, "result", "alpha", "--file", "result.md")
	add("close-unreachable", "", lanes, "close", "alpha")
	add("read-unreachable", "", lanes, "read", "alpha")
	add("start-taken-name", "herdr", lanes, "start", "alpha", "--kind", "claude", "--cwd", "/tmp")
	// An --effort given empty is refused by the billing check on a role's route too (re-review #1).
	add("start-role-empty-effort", "herdr", routing, "start", "gamma", "--role", "writer", "--effort", "", "--cwd", "/tmp")
	add("start-chain-empty-effort", "herdr", routing, "start", "gamma", "--role", "review", "--effort", "", "--cwd", "/tmp")
	add("quota-markers", "", quota, "quota")
	add("quota-markers-json", "", quota, "quota", "list", "--json")
	add("quota-clear-one", "", quota, "quota", "clear", "codex/gpt-5")
	add("quota-clear-unknown", "", quota, "quota", "clear", "pi/none")
	add("quota-clear-bad-key", "", quota, "quota", "clear", "gpt")
	add("quota-mark-cleared", "", quota, "quota", "mark", "codex/gpt-5", "--until-cleared")
	add("route-table", "", routing, "route")
	add("route-table-json", "", routing, "route", "--json")
	add("route-one", "", routing, "route", "review")
	add("route-missing-role", "", routing, "route", "coordinator")
	add("route-with-markers", "", func(t *testing.T, home string) { routing(t, home); quota(t, home) }, "route")
	add("remote-paused", "", pause, "remote", "status")
	add("remote-paused-json", "", pause, "remote", "status", "--json")
	add("remote-bad-marker", "", badPause, "remote", "status")
	add("status-paused-none", "", pause, "status")
	add("prune-archives-dry", "", archives, "prune", "--dry-run")
	add("prune-archives-dry-json", "", archives, "prune", "--dry-run", "--json", "--days", "1")
	return cases
}
