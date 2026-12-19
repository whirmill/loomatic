package dispatch

import (
	"fmt"
	"math"
	"strings"
	"sync"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Usage is `loomux`'s help.
const Usage = `usage: loomux backend [--json]
       loomux backend set rex|herdr
       loomux hosts [--json] [--timeout SECONDS]
       loomux notify on|off|status|test

Subcommands:
  backend [--json]          Print the multiplexer backend (rex or herdr) and its source:
                            LOOMUX_BACKEND, else HERDR_ENV=1, else REX_BLOCK,
                            else ` + "`backend`" + ` in ${XDG_CONFIG_HOME:-~/.config}/loomux/config.toml (this machine's
                            choice), else none: there is no built-in backend (` + "`none`" + `, exit 0; with --json
                            "backend": null). Without one, lane start, loomux-job run and loomux-service start
                            exit 2 with the fix; commands on existing lanes, jobs and services run on their
                            records' backend.
  backend set rex|herdr     Record this machine's choice in that config.toml (atomic; other keys and comments
                            are kept). It applies outside a Rex or Herdr session: inside one, the session decides.
  hosts [--json]            List the saved machines of every backend (Rex hosts, Herdr machines) without
                            connecting to any; needs no backend choice (docs/loomux.md, Machine registry;
                            ` + "`loomux hosts --help`" + `).
  notify on|off|status|test Forward root-session questions to an ntfy server (off by default; never from a
                            lane; docs/notify.md; ` + "`loomux notify --help`" + `).`

func (d Deps) muxCommand(argv []string, env shared.Env) (int, error) {
	if len(argv) == 1 && (argv[0] == "-h" || argv[0] == "--help") {
		fmt.Fprintln(d.Stdout, Usage)
		return 0, nil
	}
	if len(argv) > 0 && argv[0] == "hosts" {
		return d.hosts(argv[1:], env), nil
	}
	if len(argv) > 0 && argv[0] == "notify" {
		return d.Notify(argv[1:]), nil
	}
	if len(argv) == 3 && argv[0] == "backend" && argv[1] == "set" {
		return 0, SetBackend(argv[2], env, d.Stdout)
	}
	if len(argv) == 0 || argv[0] != "backend" || !(len(argv) == 1 || (len(argv) == 2 && argv[1] == "--json")) {
		fmt.Fprintln(d.Stderr, Usage)
		return 2, nil
	}
	selection, err := SelectBackend(env)
	if err != nil {
		return 0, err
	}
	switch {
	case len(argv) == 2:
		document := jsonvalue.NewObject("backend", nil, "reason", nil, "config", ConfigPath(env))
		if selection != nil {
			document.Set("backend", selection.Backend)
			document.Set("reason", selection.Reason)
		}
		fmt.Fprintln(d.Stdout, jsonvalue.Dump(document))
	case selection == nil:
		fmt.Fprintf(d.Stdout, "none (%s)\n", NoChoice(env))
	default:
		fmt.Fprintf(d.Stdout, "%s (%s)\n", selection.Backend, selection.Reason)
	}
	return 0, nil
}

// loomux hosts ---------------------------------------------------------------------------------------------------------

const (
	hostsSchema      = 1
	defaultTimeoutS  = 30.0
	maxTimeoutS      = 86400.0
	hostsTool        = "loomux-hosts"
	exUnavailable    = shared.ExUnavailable
	hostsDescription = "List the saved machines of every backend (Rex hosts, Herdr machines) without connecting to " +
		"any; docs/loomux.md, Machine registry."
)

func positive(value string) (float64, error) {
	seconds, err := shared.PyFloat(value)
	if err != nil {
		seconds = 0
	}
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || !(seconds > 0 && seconds <= maxTimeoutS) {
		return 0, fmt.Errorf("not a positive number of seconds up to %s: %s", jsonvalue.FormatG(maxTimeoutS),
			jsonvalue.Quote(value))
	}
	return seconds, nil
}

func (d Deps) listHosts(backend string, env shared.Env, timeout float64) shared.HostListing {
	if d.ListHosts != nil {
		return d.ListHosts(backend, env, timeout)
	}
	return provider.New(backend, hostsTool).ListHosts(timeout, env)
}

func (d Deps) hosts(argv []string, env shared.Env) int {
	var asJSON bool
	timeout := defaultTimeoutS
	parser := cli.New("loomux hosts", hostsDescription)
	parser.Stdout, parser.Stderr = d.Stdout, d.Stderr
	parser.Flag(&asJSON, "print the registry as JSON (schema 1)", "--json")
	cli.Func(parser, &timeout, positive, fmt.Sprintf("bound each backend's listing (default %s)",
		jsonvalue.FormatG(defaultTimeoutS)), "--timeout").Metavar("SECONDS")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	backend, warning := "", ""
	if selection, err := SelectBackend(env); err != nil {
		warning = "no backend: " + err.Error()
	} else if selection != nil {
		backend = selection.Backend
	}
	listings := make([]shared.HostListing, len(Backends))
	var wg sync.WaitGroup
	for index, name := range Backends {
		wg.Add(1)
		go func() {
			defer wg.Done()
			listings[index] = d.listHosts(name, env, timeout)
		}()
	}
	wg.Wait()
	var lines []string
	if warning != "" {
		lines = append(lines, warning)
	}
	for _, line := range append(lines, problems(backend, listings)...) {
		fmt.Fprintf(d.Stderr, "loomux hosts: %s\n", line)
	}
	if asJSON {
		fmt.Fprintln(d.Stdout, jsonvalue.DumpIndent(document(backend, listings), 2, false))
	} else {
		fmt.Fprintln(d.Stdout, strings.Join(table(listings), "\n"))
	}
	return exitStatus(backend, listings)
}

func optional(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func document(backend string, listings []shared.HostListing) *jsonvalue.Object {
	byBackend := jsonvalue.NewObject()
	var hosts []any
	for _, listing := range listings {
		byBackend.Set(listing.Backend, jsonvalue.NewObject("command", listing.Command, "status", listing.Status,
			"error", optional(listing.Error)))
		for _, host := range listing.Hosts {
			hosts = append(hosts, host.Object())
		}
	}
	if hosts == nil {
		hosts = []any{}
	}
	var chosen any
	if backend != "" {
		chosen = backend
	}
	return jsonvalue.NewObject("schema", int64(hostsSchema), "backend", chosen, "listings", byBackend, "hosts", hosts)
}

func exitStatus(backend string, listings []shared.HostListing) int {
	missing := map[string]bool{}
	failed := false
	for _, listing := range listings {
		if listing.Status == "missing" {
			missing[listing.Backend] = true
		}
		failed = failed || listing.Status == "failed"
	}
	if len(missing) == len(Backends) || (backend != "" && missing[backend]) {
		return exUnavailable
	}
	if failed {
		return 1
	}
	return 0
}

func problems(backend string, listings []shared.HostListing) []string {
	var lines []string
	all := true
	for _, listing := range listings {
		switch listing.Status {
		case "missing":
			chosen := ""
			if listing.Backend == backend {
				chosen = " (this machine's backend)"
			}
			lines = append(lines, fmt.Sprintf("%s: not installed%s: %s", listing.Command, chosen,
				jsonvalue.Str(optional(listing.Error))))
		case "failed":
			lines = append(lines, fmt.Sprintf("%s: %s", listing.Command, jsonvalue.Str(optional(listing.Error))))
		}
		all = all && listing.Status == "missing"
	}
	if all {
		lines = append(lines, "neither rex nor herdr is installed: no saved machine can be listed")
	}
	return lines
}

func table(listings []shared.HostListing) []string {
	var hosts []shared.Host
	for _, listing := range listings {
		hosts = append(hosts, listing.Hosts...)
	}
	if len(hosts) == 0 {
		return []string{"no saved Rex host or Herdr machine"}
	}
	width := 0
	for _, host := range hosts {
		width = max(width, len([]rune(host.Name)))
	}
	var lines []string
	for _, host := range hosts {
		var notes []string
		if !host.Enabled {
			notes = append(notes, "disabled")
		}
		if host.Unusable != nil && *host.Unusable != "" {
			notes = append(notes, *host.Unusable)
		}
		target := "-"
		if host.SSHTarget != nil && *host.SSHTarget != "" {
			target = *host.SSHTarget
		}
		line := fmt.Sprintf("%s  %s  %s", pad(host.Backend, 5), pad(host.Name, width), target)
		if len(notes) > 0 {
			line += fmt.Sprintf("  (%s)", strings.Join(notes, "; "))
		}
		lines = append(lines, line)
	}
	return lines
}

// pad is format(text, "<width"): padded with spaces to width characters.
func pad(text string, width int) string {
	if n := len([]rune(text)); n < width {
		return text + strings.Repeat(" ", width-n)
	}
	return text
}
