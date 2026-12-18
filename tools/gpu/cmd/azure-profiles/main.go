// Command azure-profiles is azure-llm's profiles helper (the port of
// tools/gpu/providers/azure/lib/azure_profiles.py): profiles, the pinned subscription, Retail prices, cloud-init, the
// az outputs the launcher reads on stdin, and the additive Pi provider. Its kit is ~/.local/share/azure-llm. Never
// reads Azure or Pi credentials.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/gpu/internal/azure"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
)

func main() { os.Exit(azure.Main(os.Args[1:], kit.Deps{})) }
