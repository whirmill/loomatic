package dotfiles

import (
	"os"

	"golang.org/x/sys/unix"
)

// openPty opens a pseudo-terminal pair (the master, and the slave without becoming this process's controlling
// terminal).
func openPty() (*os.File, *os.File, error) {
	master, name, err := openMaster()
	if err != nil {
		return nil, nil, err
	}
	slave, err := os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
