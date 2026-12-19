// Package kit is what the gpu unit's commands share: their seams (Deps), the Python exception handling of their
// main (a caught exception printed as sys.exit(str(error)) does, another as its traceback's last line), the
// environment as a dict, and the Pi agent directory.
package kit

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

// Deps are a command's seams; the zero value is the real process (os.Environ, os.Stdin/Stdout/Stderr, the clock,
// net/http's default transport).
type Deps struct {
	Environ []string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Now     func() time.Time
	Client  *http.Client
	// Kit is the provider kit's directory (the installed ~/.local/share/<kit>, or a checkout's
	// tools/gpu/providers/<provider>): the launcher names its own in KitDirVariable; empty: the installed one.
	Kit string
}

// KitDirVariable is the environment variable a kit's launcher sets to its own directory for the profile commands it
// runs (vast-profiles, azure-profiles, colab-profiles), as the Python helpers found theirs beside their own file: a
// launcher run from the checkout reads the checkout's profiles, an installed one its kit's.
const KitDirVariable = "GPU_KIT_DIR"

// Fill returns d with every unset seam set to the real one.
func (d Deps) Fill() Deps {
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdin == nil {
		d.Stdin = os.Stdin
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Client == nil {
		d.Client = &http.Client{}
	}
	if d.Kit == "" {
		for _, item := range d.Environ {
			if value, ok := strings.CutPrefix(item, KitDirVariable+"="); ok {
				d.Kit = value
			}
		}
	}
	return d
}

// Env is the environment as a dict (the last of a repeated name wins, as os.environ).
func (d Deps) Env() map[string]string {
	env := map[string]string{}
	for _, entry := range d.Environ {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return env
}

// Home is Path.home(): $HOME, else the user's home directory.
func (d Deps) Home() string {
	if home := d.Env()["HOME"]; home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return home
}

// ExpandUser is os.path.expanduser for ~ and ~/... (another user's ~name stays as it is).
func ExpandUser(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return strings.TrimSuffix(home, "/") + path[1:]
	}
	return path
}

// AgentDir is the Pi agent directory: PI_CODING_AGENT_DIR (~ expanded), else ~/.pi/agent.
func (d Deps) AgentDir() string {
	if dir := d.Env()["PI_CODING_AGENT_DIR"]; dir != "" {
		return ExpandUser(dir, d.Home())
	}
	return filepath.Join(d.Home(), ".pi/agent")
}

// Python's exception classes and their bases, for an except clause naming a base.
var bases = map[string]string{
	"JSONDecodeError":    "ValueError",
	"UnicodeDecodeError": "ValueError",
	"FileNotFoundError":  "OSError",
	"PermissionError":    "OSError",
	"IsADirectoryError":  "OSError",
	"NotADirectoryError": "OSError",
	"FileExistsError":    "OSError",
	"TimeoutError":       "OSError",
	"URLError":           "OSError",
	"HTTPError":          "URLError",
	"KeyError":           "LookupError",
	"IndexError":         "LookupError",
	"TOMLDecodeError":    "ValueError",
}

// IsA reports whether an exception of kind is caught by `except base`.
func IsA(kind, base string) bool {
	for kind != "" {
		if kind == base || base == "Exception" {
			return true
		}
		kind = bases[kind]
	}
	return false
}

// Run runs a command's main the way the Python's `if __name__ == "__main__"` did: an exception of the caught kinds
// prints its message on stderr and exits 1 (sys.exit(str(error))); another one prints the traceback's last line
// ("Kind: message") and exits 1 (the stack the Python printed above it has no Go equivalent).
func Run(stderr io.Writer, caught []string, main func() int) (code int) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		exception, ok := recovered.(*py.Exception)
		if !ok {
			panic(recovered)
		}
		if slices.ContainsFunc(caught, func(base string) bool { return IsA(exception.Kind, base) }) {
			fmt.Fprintln(stderr, exception.Message)
		} else {
			fmt.Fprintln(stderr, Traceback(exception))
		}
		code = 1
	}()
	return main()
}

// Traceback is the last line of the traceback Python prints for an uncaught exception.
func Traceback(exception *py.Exception) string {
	if exception.Message == "" {
		return exception.Kind
	}
	return exception.Kind + ": " + exception.Message
}

// Arg is sys.argv[index] (argv without the program): an IndexError when it is missing.
func Arg(argv []string, index int) string {
	if index >= len(argv) {
		py.Raise("IndexError", "list index out of range")
	}
	return argv[index]
}

// ReadStdin is sys.stdin.read() (UTF-8; a CRLF kept as Python's POSIX stdin keeps it).
func ReadStdin(stdin io.Reader) string {
	data, err := io.ReadAll(stdin)
	if err != nil {
		py.Raise("OSError", "%s", err)
	}
	return strings.ToValidUTF8(string(data), "�")
}

// Getcwd is os.getcwd(): the kernel's working directory (symlinks resolved, $PWD ignored, unlike os.Getwd).
func Getcwd() string {
	if cwd, err := syscall.Getwd(); err == nil {
		return cwd
	}
	cwd, _ := os.Getwd()
	return cwd
}
