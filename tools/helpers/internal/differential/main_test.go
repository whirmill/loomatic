package differential

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/helpers/internal/auditcodex"
	"github.com/whirmill/loomatic/tools/helpers/internal/browsersession"
	"github.com/whirmill/loomatic/tools/helpers/internal/focusedchecks"
	"github.com/whirmill/loomatic/tools/helpers/internal/nightlyrerun"
	"github.com/whirmill/loomatic/tools/helpers/internal/rexappsettings"
	"github.com/whirmill/loomatic/tools/helpers/internal/viaegress"
	"github.com/whirmill/loomatic/tools/helpers/internal/wthydrate"
)

// commandVariable makes this test binary one of the Go commands; progVariable is the prog argparse would print
// (the Python script's name); fakeWtVariable makes it the fake wt both sides run.
const (
	commandVariable = "HELPERS_DIFF_COMMAND"
	progVariable    = "HELPERS_DIFF_PROG"
	fakeWtVariable  = "HELPERS_DIFF_FAKE_WT"
)

func TestMain(m *testing.M) {
	args, prog := os.Args[1:], os.Getenv(progVariable)
	if os.Getenv(fakeWtVariable) == "1" {
		os.Exit(fakeWt(args))
	}
	switch os.Getenv(commandVariable) {
	case "":
		os.Exit(gokit.Main(m))
	case "via-egress":
		os.Exit(viaegress.Main(args, viaegress.Deps{}))
	case "rex-app-settings":
		os.Exit(rexappsettings.Main(args, rexappsettings.Deps{}))
	case "wt-hydrate":
		os.Exit(wthydrate.Main(args, wthydrate.Deps{}))
	case "audit-codex-processes":
		os.Exit(auditcodex.Main(args, auditcodex.Deps{}))
	case "focused-checks":
		os.Exit(focusedchecks.Main(args, focusedchecks.Deps{Prog: prog}))
	case "browser-session":
		os.Exit(browsersession.Main(args, browsersession.Deps{Prog: prog}))
	case "nightly-rerun":
		os.Exit(nightlyrerun.Main(args, nightlyrerun.Deps{Prog: prog}))
	}
	os.Exit(99)
}

// fakeWt is wt-hydrate's fake wt (tools/helpers/tests/test_wt_hydrate.py's FAKE_WT): it logs its argv; `config show`
// prints FAKE_WT_USER; `step copy-ignored` plans FAKE_WT_ENTRIES minus the --config-set excludes.
func fakeWt(argv []string) int {
	line, _ := json.Marshal(map[string]any{"tool": "wt", "argv": argv})
	if log, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		log.Write(append(line, '\n'))
		log.Close()
	}
	if len(argv) >= 2 && argv[0] == "config" && argv[1] == "show" {
		fmt.Printf("{\"user\": {\"config\": %s}, \"project\": {}}\n", os.Getenv("FAKE_WT_USER"))
		return 0
	}
	var excludes []string
	for index, arg := range argv {
		if arg == "--config-set" {
			_, raw, _ := strings.Cut(argv[index+1], "=")
			json.Unmarshal([]byte(raw), &excludes)
		}
	}
	var plan []map[string]string
	json.Unmarshal([]byte(os.Getenv("FAKE_WT_ENTRIES")), &plan)
	kept := []map[string]string{}
	for _, item := range plan {
		excluded := false
		for _, pattern := range excludes {
			if strings.HasPrefix(pattern, "/") {
				excluded = excluded || strings.Trim(pattern, "/") == item["path"]
				continue
			}
			name := item["path"][strings.LastIndex(item["path"], "/")+1:]
			matched, _ := path.Match(strings.TrimRight(pattern, "/"), name)
			excluded = excluded || (matched && (!strings.HasSuffix(pattern, "/") || item["kind"] == "dir"))
		}
		if !excluded {
			kept = append(kept, item)
		}
	}
	dry := strings.Contains(strings.Join(argv, "\x00"), "--dry-run")
	outcome := map[bool]string{true: "planned", false: "copied"}[dry]
	out, _ := json.Marshal(map[string]any{"outcome": outcome, "dry_run": dry, "from": os.Getenv("FAKE_WT_FROM"),
		"entries": kept, "files": len(kept), "written": len(kept)})
	fmt.Println(string(out))
	return 0
}
