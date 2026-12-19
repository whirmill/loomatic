// Package gitff is git-ff-default (an entry of the loomux binary; formerly mux's Python launcher): fast-forward the default branch of each
// repository's primary checkout, only when safe (fetch origin, `git merge --ff-only` on the default branch checked
// out), and never while a lane, a service, another Herdr pane or a Rex block uses the checkout (--force skips that
// check). One line per repository; exit 0 whatever each outcome, 2 on a usage error.
package gitff

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const prog = "git-ff-default"

// Deps are the command's seams; the zero value is the process's own.
type Deps struct {
	Stdout, Stderr io.Writer
}

func floatValue(value string) (float64, error) {
	number, err := shared.PyFloat(value)
	if err != nil {
		return 0, fmt.Errorf("invalid float value: '%s'", value)
	}
	return number, nil
}

// Main is git-ff-default.
func Main(argv []string, d Deps) (code int) {
	stdout, stderr := d.Stdout, d.Stderr
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			failure, ok := recovered.(crash)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(stderr, "%s: %s\n", prog, failure.name)
			code = 1
		}
	}()
	timeoutS := 45.0
	if raw := os.Getenv("GIT_FF_DEFAULT_TIMEOUT_S"); raw != "" {
		value, err := shared.PyFloat(raw)
		if err != nil { // float() at import: Python's ValueError traceback
			fmt.Fprintf(stderr, "%s: ValueError: %s\n", prog, err)
			return 1
		}
		timeoutS = value
	}
	parser := cli.New(prog, description)
	parser.RawDescription = true
	parser.Stdout, parser.Stderr = stdout, stderr
	cli.Func(parser, &timeoutS, floatValue, "the whole run's time budget (default 45, or $GIT_FF_DEFAULT_TIMEOUT_S)",
		"--timeout").Metavar("S")
	var force bool
	parser.Flag(&force, "update even while a lane, service, another pane or a Rex block uses the checkout", "--force")
	var paths []string
	parser.Args(&paths, "PATH", cli.Any, "")
	if exit, ok := parser.Run(argv); !ok {
		return exit
	}
	if timeoutS <= 0 {
		parser.PrintError("--timeout must be positive")
		return cli.ExitUsage
	}
	r := &run{infinite: math.IsInf(timeoutS, 1) || math.IsNaN(timeoutS)}
	if !r.infinite {
		r.deadline = time.Now().Add(time.Duration(timeoutS * float64(time.Second)))
	}
	seen := map[string]bool{}
	u := &users{run: r}
	ownPane := os.Getenv("HERDR_PANE_ID")
	if len(paths) == 0 {
		paths = []string{cwd()}
	}
	for _, raw := range paths {
		path := absolute(raw)
		top, err := r.primary(path)
		if err != nil {
			var skipped *skip
			if !errors.As(err, &skipped) {
				return fail(stderr, err)
			}
			fmt.Fprintf(stdout, "%s: skipped (%s)\n", show(path), skipped.reason)
			continue
		}
		if seen[top] {
			continue
		}
		seen[top] = true
		asked := false // whether this repository got as far as the in-use check
		var inUse func() ([]string, error)
		if !force {
			inUse = func() ([]string, error) {
				asked = true
				return u.of(realpath(top), ownPane), nil
			}
		}
		line, err := r.fastForward(top, inUse)
		if err != nil {
			var skipped *skip
			if !errors.As(err, &skipped) {
				return fail(stderr, err)
			}
			line = "skipped (" + skipped.reason + ")"
		}
		if asked && u.note != "" {
			line += "; note: " + u.note
		}
		fmt.Fprintf(stdout, "%s: %s\n", show(top), line)
	}
	return 0
}

// fail is an unexpected OS error (git cannot start): Python's traceback, one line here (exit 1).
func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "%s: %s\n", prog, shared.OSErrorText(err))
	return 1
}
