package lane

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"golang.org/x/sys/unix"
)

// ownProcess is whether pid runs this test binary (processArgs' executable is it): macOS shows no other process's
// environment, not even a child's (kern.procargs2 ends after its arguments, #425), so the run's mark cannot be read
// there. This binary is a file of this run only (go test links it in a new owner-only directory): the fakes, their
// wrappers (exec of it), the lanes (links to it) and the lane runner (Self) all run it, and a child it forked runs it
// until its exec. An executable given relative to a directory unknown here, or not readable, is never this binary's;
// never without a mark (the hermetic run, gokit.Main).
func ownProcess(pid int) bool {
	executable, _ := processArgs(pid)
	if runMark() == "" || !filepath.IsAbs(executable) {
		return false
	}
	self, err := testBinary()
	if err != nil {
		return false
	}
	info, err := os.Stat(executable)
	return err == nil && os.SameFile(info, self)
}

// testBinary is this test binary's file.
var testBinary = sync.OnceValues(func() (os.FileInfo, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.Stat(self)
})

// processArgs are the executable pid was started from (the path its exec was given) and its arguments, as
// kern.procargs2 shows them: argc, the executable path and its padding, then argc arguments, each NUL-terminated (an
// empty first argument reads as padding, a later one as itself); "" and nil when they cannot be read: another user's
// process, a zombie, one gone.
func processArgs(pid int) (string, []string) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(data) < 4 {
		return "", nil
	}
	argc := int(binary.LittleEndian.Uint32(data[:4]))
	rest := data[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return "", nil
	}
	executable := string(rest[:end])
	rest = rest[end:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	var argv []string
	for len(argv) < argc {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return "", nil
		}
		argv = append(argv, string(rest[:end]))
		rest = rest[end+1:]
	}
	return executable, argv
}

// startedWith is whether pid's exec of argv is done (before it, a child shows this process's arguments).
func startedWith(pid int, argv []string) bool {
	_, shown := processArgs(pid)
	return slices.Equal(shown, argv)
}
