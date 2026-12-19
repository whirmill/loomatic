// Package smoke is the provider smoke's read-only half (`loomux --as=provider-smoke`), run by the runtime probe
// installer/checks/check_provider_smoke.py (verify --live) against the real multiplexer: the provider's list_hosts,
// and with a workspace its list_panes, then describe and capture of the caller's own pane (capture reads
// service.ReadyLines lines, the most a --ready poll reads). It never writes, starts or stops anything. The probe
// builds this binary from the checkout (the Python providers it imported went with the loomux switchover, #310).
package smoke

import (
	"fmt"
	"io"
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/service"
)

// Entry is the binary's internal entry name.
const Entry = "provider-smoke"

// Deps are the smoke's outside world.
type Deps struct {
	Stdout, Stderr io.Writer
	// New builds the named provider (nil: provider.New).
	New func(name, tool string) provider.Provider
}

// Main is `loomux --as=provider-smoke <rex|herdr> [<workspace> [<own pane>]]`: one line naming what passed (exit
// 0), or one line naming what failed (exit 1); 2 on a usage error.
func Main(argv []string, d Deps) int {
	if len(argv) < 1 || len(argv) > 3 || (argv[0] != "rex" && argv[0] != "herdr") {
		fmt.Fprintln(d.Stderr, "usage: loomux --as=provider-smoke rex|herdr [WORKSPACE [PANE]]")
		return 2
	}
	build := d.New
	if build == nil {
		build = provider.New
	}
	name := argv[0]
	p := build(name, "loomux-job")
	fail := func(format string, args ...any) int {
		fmt.Fprintf(d.Stderr, format+"\n", args...)
		return 1
	}
	listing := p.ListHosts(30, nil)
	if listing.Status != "listed" {
		why := ""
		if listing.Error != nil {
			why = *listing.Error
		}
		return fail("the %s provider's list_hosts: %s %s (%s)", name, listing.Command, listing.Status, why)
	}
	done := []string{fmt.Sprintf("list_hosts (%d)", len(listing.Hosts))}
	if len(argv) > 1 && argv[1] != "" {
		workspace := argv[1]
		panes, err := p.ListPanes(&workspace)
		if err != nil {
			return fail("the %s provider: %s", name, err.Error())
		}
		done = append(done, fmt.Sprintf("list_panes (%d)", len(panes)))
		if len(argv) > 2 && argv[2] != "" {
			own := argv[2]
			session, label := p.Describe(own)
			var parts []string
			for _, part := range []string{session, label} {
				if part != "" {
					parts = append(parts, part)
				}
			}
			where := strings.Join(parts, " / ")
			if where == "" {
				where = "unnamed"
			}
			done = append(done, fmt.Sprintf("describe (%s)", where))
			if _, err := p.Capture(own, service.ReadyLines); err != nil {
				return fail("the %s provider: %s", name, err.Error())
			}
			done = append(done, fmt.Sprintf("capture (%d lines)", service.ReadyLines))
		}
	}
	fmt.Fprintf(d.Stdout, "%s provider primitives %s\n", name, strings.Join(done, ", "))
	return 0
}
