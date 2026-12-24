// Command nightly-rerun reruns an on-demand CI run's failed jobs once when no runner acquired them (on-demand-rerun.yml):
//
//	nightly-rerun --repo OWNER/NAME --run-id ID --attempt N [--dry-run]
//
// `gh run rerun <id> --failed` runs only on the run's first attempt and only when every failed job is one no runner
// acquired; a requested rerun is logged as a notice annotation. gh reads GH_TOKEN. Exit 1 when gh fails.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/nightlyrerun"
)

func main() {
	os.Exit(nightlyrerun.Main(os.Args[1:], nightlyrerun.Deps{}))
}
