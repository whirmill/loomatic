package lane

import (
	"bytes"
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// processEnviron is the environment pid was started with (kern.procargs2: argc, the executable path and its padding,
// argc arguments, then the environment, each NUL-terminated); nil when it cannot be read: another user's process, a
// zombie, one gone.
func processEnviron(pid int) []string {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(data) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(data[:4]))
	rest := data[4:]
	end := bytes.IndexByte(rest, 0) // the executable path
	if end < 0 {
		return nil
	}
	rest = rest[end:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	var environ []string
	for index := 0; len(rest) > 0; index++ {
		end := bytes.IndexByte(rest, 0)
		if end < 0 || (end == 0 && index >= argc) { // an empty argument counts; an empty entry ends the environment
			break
		}
		if index >= argc {
			environ = append(environ, string(rest[:end]))
		}
		rest = rest[end+1:]
	}
	return environ
}
