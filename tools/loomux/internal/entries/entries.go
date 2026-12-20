// Package entries builds the mux unit's tools over their providers: loomux-job and loomux-service on Rex (mux_rex/job.py,
// mux_rex/service.py) and on Herdr (the herdr-job and herdr-service entries, which loomux-job and loomux-service run in
// process since #334). A job's or a service's pane runs this same program again as its runner: the program, then
// `--as=<entry>` (the entry that runs it), then the runner's arguments.
package entries

import (
	"os"
	"path/filepath"

	"github.com/whirmill/loomatic/tools/loomux/internal/job"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/service"
)

// The internal entries a pane's runner names (`--as=<entry>`). herdr-job and herdr-service are former command names
// too, for one compatibility release (#334): the lines panes an older release started type (`herdr-service run`,
// `exited`, `shell`) and the --machine call of a machine still on the previous release (docs/cleanup.md).
const (
	RexJob       = "rex-job"
	HerdrJob     = "herdr-job"
	RexService   = "rex-service"
	HerdrService = "herdr-service"
)

// Self is this program's file (the multi-call binary every command links to).
func Self() string {
	path, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// Runner is what a pane runs to start this program as entry.
func Runner(entry string) []string { return []string{Self(), "--as=" + entry} }

// Job is loomux-job on backend ("rex" | "herdr").
func Job(backend string) *job.Core {
	if backend == "herdr" {
		return job.New(provider.New("herdr", "loomux-job"), HerdrJobDoc, Runner(HerdrJob))
	}
	return job.New(provider.New("rex", "loomux-job"), RexJobDoc, Runner(RexJob))
}

// Service is loomux-service on backend ("rex" | "herdr").
//
// On Herdr, --machine sends LOOMUX_BACKEND=herdr (RemoteBackend) with the command herdr-service (its Prog): a machine
// still on the previous release has only herdr-service, and one on this release runs it as the Herdr entry. The
// next release (N+1, when docs/cleanup.md drops the herdr-* links) sends loomux-service instead, which the backend
// variable sent here already routes to Herdr.
func Service(backend string) *service.Core {
	if backend == "herdr" {
		return service.New(provider.New("herdr", "loomux-service"), service.Entry{Prog: "herdr-service",
			Doc: HerdrServiceDoc, Runner: Runner(HerdrService), StateParts: []string{"herdr-service"},
			StartWorkspaceHelp:   "the workspace to open the tab in (default: services)",
			RestartWorkspaceHelp: "start it in this workspace instead of the default/recorded one",
			MachineHelp:          "a saved Herdr machine: run this command there", RemoteBackend: true, LegacyHooks: true})
	}
	return service.New(provider.New("rex", "loomux-service"), service.Entry{Prog: "loomux-service", Doc: RexServiceDoc,
		Runner: Runner(RexService), StateParts: []string{"loomux-service", "rex"}, Pretty: true,
		StartWorkspaceHelp:   "the Rex session to open the window in (default: services)",
		RestartWorkspaceHelp: "start it in this Rex session instead of the default/recorded one",
		MachineHelp:          "a Rex host (rex hosts): run this command there", RemoteBackend: true})
}
