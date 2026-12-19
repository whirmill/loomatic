package tui

// test_bootstrap_mux_backend.py's selector tests: the mux backend choice cycles from unset and is never forced.

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) {
	if os.Getenv(selectorChild) == "1" {
		os.Exit(runSelectorChild())
	}
	os.Exit(gokit.Main(m))
}

var muxItems = []Item{{Name: "mux", Section: "component", Group: "shell"},
	{Name: "zsh", Section: "component", Group: "shell"}}

func selector(offer bool, selected ...string) *Model {
	return New(muxItems, selected, map[string]string{"os": "linux", "package_manager": "apt"}, offer)
}

func TestTheChoiceCyclesFromUnsetAndIsNeverForced(t *testing.T) {
	model := selector(true, "mux", "zsh")
	if model.MuxBackend != "" {
		t.Fatal("a backend is chosen before any key")
	}
	lines := model.MuxBackendLines()
	found := false
	for _, line := range lines {
		found = found || line == "Mux backend outside sessions: not set (m to choose; nothing is written, no backend "+
			"installed)"
	}
	if !found {
		t.Fatalf("lines %q", lines)
	}
	linux := false
	for _, line := range lines {
		linux = linux || strings.Contains(line, "On Linux, Herdr is the local terminal UI and Rex a server")
	}
	if !linux {
		t.Fatalf("lines %q", lines)
	}
	var seen []string
	for range 3 {
		model.CycleMuxBackend()
		seen = append(seen, model.MuxBackend)
	}
	if !reflect.DeepEqual(seen, []string{"rex", "herdr", ""}) {
		t.Fatalf("seen %q", seen)
	}
}

func TestNoChoiceWithoutTheOfferOrWithoutMux(t *testing.T) {
	for _, model := range []*Model{selector(false, "mux"), selector(true, "zsh")} {
		model.CycleMuxBackend()
		if model.MuxBackend != "" || len(model.MuxBackendLines()) != 0 {
			t.Fatalf("got %q, %q", model.MuxBackend, model.MuxBackendLines())
		}
	}
}
