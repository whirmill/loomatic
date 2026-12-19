package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// selectorChild makes the test binary the selector process the terminal tests start (TestMain): Run on its terminal.
const selectorChild = "LOOMATIC_TUI_SELECTOR_CHILD"

func runSelectorChild() int {
	model := New(muxItems, []string{"zsh"}, map[string]string{"os": "linux", "package_manager": "apt"}, false)
	chosen, err := model.Run()
	if errors.Is(err, ErrAborted) {
		fmt.Fprintln(os.Stderr, "child: aborted")
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "child: error:", err)
		return 3
	}
	fmt.Fprintln(os.Stderr, "child: chose", strings.Join(chosen, ","))
	return 0
}
