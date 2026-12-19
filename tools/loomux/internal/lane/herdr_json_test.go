package lane

// HerdrJSON's start failure names the call from the words it has (review B of PR #323): one word is no index past
// its arguments.

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAHerdrCallThatCannotStartNamesItsWordsWhateverTheirCount(t *testing.T) {
	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty")) // no herdr
	for _, args := range [][]string{{"status"}, {"pane", "list"}} {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("%v: panicked: %v", args, recovered)
				}
			}()
			_, err := HerdrJSON(nil, args...)
			if err == nil || !strings.HasPrefix(errText(err), "herdr "+strings.Join(args, " ")+": ") {
				t.Errorf("%v: %v", args, err)
			}
		}()
	}
}
