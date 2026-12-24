package lane

// #498: `lane status` (text and --json) shows each lane's model, effort and role class as its start resolved them, a
// `--role` start without --route included (its route record is null), on Herdr and on Rex alike, and for a lane on
// another machine (its machine's row, else its pointer's).

import (
	"encoding/json"
	"strings"
	"testing"
)

// statusRow is lane's row of a `status --json` output (nil when it lists none).
func statusRow(t *testing.T, out, lane string) map[string]any {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, row := range rows {
		if row["lane"] == lane {
			return row
		}
	}
	return nil
}

func TestAStatusRowShowsTheModelEffortAndClassItsRoleStartResolved(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing("[roles.writer]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\neffort = \"high\"\n")
		if code, out, errs := e.start(checks, "lane-w", "--role", "writer"); code != 0 {
			t.Fatal(code, out, errs)
		}
		if code, out, errs := e.start(checks, "lane-b", "--kind", "claude"); code != 0 {
			t.Fatal(code, out, errs)
		}
		code, out, errs := e.run("status", "--json", "--all")
		row := statusRow(t, out, "lane-w")
		if code != 0 || row == nil || row["kind"] != "claude" || row["model"] != "claude-opus-5-5" ||
			row["effort"] != "high" || row["role"] != "writer" || row["class"] != "write" || row["route"] != nil {
			t.Fatalf("%d %v %s", code, row, errs)
		}
		bare := statusRow(t, out, "lane-b")
		if bare == nil || bare["model"] != nil || bare["effort"] != nil || bare["class"] != nil {
			t.Fatalf("a bare start: %v", bare)
		}
		code, out, errs = e.run("status", "--all")
		if code != 0 || !strings.Contains(out, "\n  runs: model claude-opus-5-5, effort high; role writer, class write\n") ||
			strings.Count(out, "  runs: ") != 1 {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestAForwardedStatusRowShowsTheModelEffortAndClassItsStartResolved(t *testing.T) {
	f := newForward(t)
	f.start("adv-x", []string{"--role", "advisor", "--model", "claude-a", "--effort", "high"})
	for _, down := range []bool{false, true} {
		var extra []string
		if down { // its machine not answering: the pointer's (as from a machine one version behind)
			extra = []string{"FAKE_SSH_DOWN=1"}
		}
		shown := f.lane([]string{"status", "--json"}, extra...)
		row := statusRow(t, shown.stdout, "adv-x")
		if shown.code != 0 || row == nil || row["machine"] != "box2" || row["model"] != "claude-a" ||
			row["effort"] != "high" || row["role"] != "advisor" || row["class"] != "advise" {
			t.Fatalf("down %v: %v: %v", down, row, shown)
		}
		if text := f.lane([]string{"status"}, extra...).stdout; !strings.Contains(text,
			"\n  runs: model claude-a, effort high; role advisor, class advise\n") {
			t.Errorf("down %v: %s", down, text)
		}
	}
}
