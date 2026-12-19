// Command loomgpu is the gpu unit's one binary (#334): the GPU kits' Go commands, `loomgpu provider|helper|bench|eval`
// and `loomgpu profiles vast|azure|colab` (internal/loomgpu). Installed once as ~/.local/bin/loomgpu by the kit
// components and linked under the former names each kit installed (gpu-provider, gpu-helper, gpu-bench, gpu-eval and
// the kit's *-profiles) for one release, it runs the command its name says; a first argument --as=<name> names the
// command whatever the binary's name. Exit 2 on a usage error; bench exits 130 when interrupted.
package main

import (
	"os"
	"os/signal"

	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/loomgpu"
)

func main() {
	command, argv, help, err := loomgpu.Resolve(os.Args)
	if err == nil && command.Bench() {
		// Ctrl-C ends a bench run like the Python's KeyboardInterrupt: exit 130.
		interrupts := make(chan os.Signal, 1)
		signal.Notify(interrupts, os.Interrupt)
		go func() {
			<-interrupts
			os.Exit(130)
		}()
	}
	os.Exit(loomgpu.Execute(command, argv, help, err, kit.Deps{}))
}
