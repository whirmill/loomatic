// Command gpu-eval runs the GPU kits' agentic quality eval against a Pi model ID of any provider (the port of
// tools/gpu/eval/run_eval.py): `pi -p --no-session --mode json` per (task, repeat) in a fresh temporary directory,
// each run scored automatically, one JSON report written and a summary table printed. Never modifies ~/.pi and needs
// no secret.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/gpu/internal/eval"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
)

func main() { os.Exit(eval.Main(os.Args[1:], kit.Deps{})) }
