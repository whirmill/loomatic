// Command vast-profiles is vast-llm's profiles helper (the port of tools/gpu/providers/vast/lib/vast_profiles.py):
// list | env [PROFILE] | manifest PROFILE | pi-sync | search-query | offer-table | pick-offer | setup-minutes |
// hf-files. Its kit is ~/.local/share/vast-llm. Never reads Vast or Pi credentials.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

func main() { os.Exit(vast.Main(os.Args[1:], kit.Deps{})) }
