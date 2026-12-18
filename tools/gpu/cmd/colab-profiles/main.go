// Command colab-profiles is colab-llm's profiles helper (the port of tools/gpu/providers/colab/lib/colab_profiles.py):
// list | env [PROFILE] | pi-sync | cancel-job SESSION. The profiles are ~/.config/colab-llm/profiles.json, the catalog
// the kit's (~/.local/share/colab-llm). Never opens auth.json.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/gpu/internal/colab"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
)

func main() { os.Exit(colab.Main(os.Args[1:], kit.Deps{})) }
