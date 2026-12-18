// Command via-egress runs one command with its HTTPS traffic leaving from the egress machine (borrowed network
// egress, docs/orchestration.md): it checks the reverse SOCKS forward on 127.0.0.1:${VIA_EGRESS_PORT:-1080}, then
// execs the command with HTTPS_PROXY, https_proxy, ALL_PROXY and all_proxy set for it alone. `via-egress --check`
// only checks the forward. Exit 69 when the forward is down (nothing runs), 127 when the command cannot run, else the
// command's.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/viaegress"
)

func main() {
	os.Exit(viaegress.Main(os.Args[1:], viaegress.Deps{}))
}
