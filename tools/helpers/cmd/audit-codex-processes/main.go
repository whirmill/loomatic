// Command audit-codex-processes is the read-only tool-process census (docs/codex.md): the processes of the known
// tool families (Chrome DevTools, Playwright CLI, aikido, REPLs, plugin servers) with their count and RSS per
// family, as JSON. Heuristic: RSS may double-count shared pages; age, PPID=1 and sleep do not establish abandonment
// or safe cleanup. No argv or environment is emitted. Not installed: run it from the repository with
// `go run ./tools/helpers/cmd/audit-codex-processes`.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/auditcodex"
)

func main() {
	os.Exit(auditcodex.Main(os.Args[1:], auditcodex.Deps{}))
}
