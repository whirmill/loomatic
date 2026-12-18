// Command gpu-provider is the GPU provider interface (the port of tools/gpu/lib/gpu.py) Pi's /gpu calls: describe |
// plan PROVIDER [--cwd DIR] [SUB [ARG...]] | complete PREFIX. Every paid step asks for confirmation, every deadline is
// required and capped. Never calls a provider, reads a credential or starts anything.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/gpu/internal/iface"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
)

func main() { os.Exit(iface.Main(os.Args[1:], kit.Deps{})) }
