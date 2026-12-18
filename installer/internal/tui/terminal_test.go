package tui

// The selector's terminal side, which Python's curses gave it and no Python test exercised: textwrap.wrap's filling
// (expected lines frozen from Python's textwrap.wrap), curses' key codes from the raw terminal's escape sequences,
// the curses loop's keys, and when the selector launches.

import (
	"errors"
	"io"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWrapIsTextwrapWrap(t *testing.T) {
	for _, item := range []struct {
		text  string
		width int
		want  []string
	}{
		{"ab cdefghijkl", 5, []string{"ab cd", "efghi", "jkl"}},
		{"hello world foo", 7, []string{"hello", "world", "foo"}},
		{"abcdefghij", 4, []string{"abcd", "efgh", "ij"}},
		{"a  b   c", 5, []string{"a  b", "c"}},
		{"", 5, nil},
		{"  ab", 5, []string{"  ab"}},
		{"ab\tc", 8, []string{"ab", "c"}},
		{"ab  ", 3, []string{"ab"}},
		{" x", 1, []string{"x"}},
		{"c\nbxé\nqycbxxy", 4, []string{"c", "bxé", "qycb", "xxy"}},
		{"- Installs ~/.local/bin/hello with the pinned Go.", 20, []string{"- Installs", "~/.local/bin/hello", "with the pinned Go."}},
		{"~/.config/very/long/path/to/target/file.toml", 10, []string{"~/.config/", "very/long/", "path/to/ta", "rget/file.", "toml"}},
	} {
		if got := Wrap(item.text, item.width); !slices.Equal(got, item.want) {
			t.Errorf("Wrap(%q, %d) = %q, want %q", item.text, item.width, got, item.want)
		}
	}
}

func TestReadKeyDecodesTheTerminalsSequencesAsCursesKeys(t *testing.T) {
	for input, want := range map[string]int{"\x1b[A": KeyUp, "\x1bOA": KeyUp, "\x1b[B": KeyDown, "\x1bOB": KeyDown, "\x1b[5~": KeyPageUp,
		"\x1b[6~": KeyPageDown, "\x1bOM": KeyEnter, "\x1b": KeyEscape, "\x1bx": KeyEscape, "q": 'q', " ": ' ', "\r": 13, "é": 'é',
		"\x1b[C": 0} {
		got, err := ReadKey(NewKeys(strings.NewReader(input)))
		if err != nil || got != want {
			t.Errorf("ReadKey(%q) = %d %v, want %d", input, got, err, want)
		}
	}
	if _, err := ReadKey(NewKeys(strings.NewReader(""))); err == nil {
		t.Error("no error at the end of the input")
	}
}

// The curses loop's keys: moves clamped to the list, Enter applies, q/Q/Esc leave without applying.
func TestKeysMoveApplyAndLeaveAsTheCursesLoop(t *testing.T) {
	var items []Item
	for _, name := range strings.Split("abcdefghijkl", "") {
		items = append(items, Item{Name: name, Section: "component"})
	}
	model := New(items, nil, map[string]string{}, false)
	for _, step := range []struct {
		key, index int
	}{{KeyUp, 0}, {'j', 1}, {KeyDown, 2}, {'k', 1}, {KeyPageDown, 9}, {KeyPageDown, 11}, {'j', 11}, {KeyPageUp, 3}, {KeyPageUp, 0}} {
		if model.Key(step.key) || model.Index != step.index {
			t.Errorf("key %d: index %d, want %d", step.key, model.Index, step.index)
		}
	}
	for _, key := range []int{10, 13, KeyEnter} {
		model := New(items, nil, map[string]string{}, false)
		if !model.Key(key) || !model.Applied {
			t.Errorf("key %d did not apply", key)
		}
	}
	for _, key := range []int{'q', 'Q', KeyEscape} {
		model := New(items, nil, map[string]string{}, false)
		if !model.Key(key) || model.Applied {
			t.Errorf("key %d did not leave unapplied", key)
		}
	}
}

// The selector launches only with a terminal on both ends, never with --yes or a list given.
func TestTheSelectorLaunchesOnlyOnATerminalWithoutYesOrAList(t *testing.T) {
	for _, item := range [][2]bool{{true, false}, {false, true}, {true, true}, {false, false}} {
		if ShouldLaunch(item[0], item[1]) {
			t.Errorf("ShouldLaunch(yes=%v, list=%v) without a terminal", item[0], item[1])
		}
	}
	saved := isTerminal
	t.Cleanup(func() { isTerminal = saved })
	isTerminal = func(int) bool { return true }
	for _, item := range [][3]bool{{true, false, false}, {false, true, false}, {true, true, false}, {false, false, true}} {
		if got := ShouldLaunch(item[0], item[1]); got != item[2] {
			t.Errorf("ShouldLaunch(yes=%v, list=%v) on a terminal = %v", item[0], item[1], got)
		}
	}
}

// A sequence split across reads (a slow terminal, SSH) still decodes as curses' ESCDELAY lets it; a lone Esc stays
// Esc once the delay passes; Ctrl-C reads as SIGINT.
func TestReadKeyWaitsForASplitSequenceAndCtrlCInterrupts(t *testing.T) {
	for _, item := range []struct {
		parts []string
		want  int
	}{{[]string{"\x1b", "[A"}, KeyUp}, {[]string{"\x1b[", "6~"}, KeyPageDown}, {[]string{"\x1b[5", "~"}, KeyPageUp},
		{[]string{"\x1b"}, KeyEscape}} {
		reader, writer := io.Pipe()
		go func() {
			for _, part := range item.parts {
				writer.Write([]byte(part))
				time.Sleep(EscapeDelay / 4)
			}
		}()
		got, err := ReadKey(NewKeys(reader))
		if err != nil || got != item.want {
			t.Errorf("ReadKey(%q in parts) = %d %v, want %d", item.parts, got, err, item.want)
		}
		writer.Close()
	}
	var stop *Interrupted
	if _, err := ReadKey(NewKeys(strings.NewReader("\x03"))); !errors.As(err, &stop) || stop.Signal != syscall.SIGINT {
		t.Errorf("Ctrl-C read as %v, want SIGINT", err)
	}
}
