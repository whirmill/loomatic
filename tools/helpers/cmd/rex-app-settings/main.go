// Command rex-app-settings applies the managed Rex.app settings through client actions (docs/rex.md):
//
//	rex-app-settings apply [--client ID] [--dry-run]
//	rex-app-settings show
//
// The [mac] table of ~/.config/rex/app-settings.toml (REX_APP_SETTINGS overrides the path) goes to every connected
// macOS app and the [ios] table to every iOS app, or only to the app whose client ID ends with --client. Exit 0 done,
// 1 a setting failed or the file is unusable, 2 usage, 3 no connected app.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/rexappsettings"
)

func main() {
	os.Exit(rexappsettings.Main(os.Args[1:], rexappsettings.Deps{}))
}
