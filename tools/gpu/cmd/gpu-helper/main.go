// Command gpu-helper is what the GPU kits' launchers ran as inline `python3 -I -c` snippets on Loomatic's machines
// (flow.sh's json and at, vast-llm's instance listings, colab-llm's record and tunnel checks) and colab's hfsize.py.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/gpu/internal/helper"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
)

func main() { os.Exit(helper.Main(os.Args[1:], kit.Deps{})) }
