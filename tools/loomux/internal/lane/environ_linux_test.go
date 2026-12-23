package lane

import (
	"os"
	"strconv"
	"strings"
)

// processEnviron is the environment pid was started with (its /proc environ); nil when it cannot be read: another
// user's process, a zombie, one gone.
func processEnviron(pid int) []string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil || len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}
