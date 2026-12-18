// Package differential holds the black-box differential check of the helpers' Go ports against the Python they
// replace (differential_test.go): each command line runs once through the Python script and once through the Go
// command, in the same fixture, and the exit code, stdout, stderr and the fixture's observable effects must match.
package differential
