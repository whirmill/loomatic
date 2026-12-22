//go:build !race

package gokit

// raceEnabled: this test binary is built with the race detector (go test -race).
const raceEnabled = false
