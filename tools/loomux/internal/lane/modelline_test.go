package lane

// The model line `lane start` prints for an agy lane (#534): agy draws its model's display name, never the ID the route
// names, and may draw it after the multiplexer calls it started. The screens (testdata/agy): idle.txt is the end of an
// idle agy 1.6.1 pane, captured on 2026-12-26; start-banner.txt is that screen under the two banner lines seen at a
// start of the same day.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

const (
	agyCarbon   = "gemini-4-carbon-high"
	noModelLine = "model: no model line on screen; check it before prompting"
)

// agyScreen is a screen of testdata/agy.
func agyScreen(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "agy", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// startShowing starts lane with flags in a pane that shows first, and then, after draws, next: the start's output and
// how long it took.
func (e *engine) startShowing(t *testing.T, lane, first, next string, draws time.Duration, flags ...string) (string,
	time.Duration) {
	t.Helper()
	checks := e.logins()
	checks.agyModels = string(sample(t, "agy-models.txt"))
	drawn := make(chan struct{})
	e.fake.opened = func(pane *fakes.Pane) {
		pane.Screen = first
		id := pane.PaneID
		go func() {
			defer close(drawn)
			if next != "" {
				time.Sleep(draws) // sleep fake: the harness draws its banner this long after its pane opened
				e.fake.setPane(id, func(pane *fakes.Pane) { pane.Screen = next })
			}
		}()
	}
	defer func() { e.fake.opened = nil }()
	began := time.Now()
	code, out, errs := e.start(checks, lane, flags...)
	took := time.Since(began)
	if code != 0 {
		t.Fatalf("%s: %d %s %s", lane, code, out, errs)
	}
	<-drawn
	return out, took
}

func TestAnAgyStartPrintsTheModelLineItShows(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		banner, idle := agyScreen(t, "start-banner.txt"), agyScreen(t, "idle.txt")
		for lane, c := range map[string]struct {
			model, first, next, line string
		}{
			"drawn":       {agyCarbon, banner, "", "Gemini Carbon (High)"},
			"drawn-later": {agyCarbon, "", banner, "Gemini Carbon (High)"},
			"status-line": {agyCarbon, idle, "", "? for shortcuts Gemini Carbon · high"},
			"neon":        {agyNeon, "", strings.ReplaceAll(banner, "Carbon", "Neon"), "Gemini Neon (High)"},
		} {
			out, _ := e.startShowing(t, lane, c.first, c.next, 3*time.Second, "--kind", "agy", "--model", c.model)
			if !strings.Contains(out, "; model: "+c.line+"\n") {
				t.Errorf("%s: %s", lane, out)
			}
		}
	})
}

// No banner, another model's or another effort's, and the start's own command line are no model line: the start waits
// for one within its bound, then says so.
func TestAnAgyStartWithoutItsModelOnScreenStillWarns(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		banner := agyScreen(t, "start-banner.txt")
		for lane, c := range map[string]struct{ model, screen string }{
			"blank":        {agyCarbon, ""},
			"no-banner":    {agyCarbon, "  Antigravity CLI 1.6.1\n>\n? for shortcuts\n"},
			"other-model":  {agyNeon, banner},
			"other-effort": {"gemini-4-carbon-low", banner},
			"command-line": {"gemini-helium-high", "$ agy --dangerously-skip-permissions --model gemini-helium-high\n"},
		} {
			out, took := e.startShowing(t, lane, c.screen, "", 0, "--kind", "agy", "--model", c.model)
			if !strings.Contains(out, "; "+noModelLine+"\n") || took < 10*time.Second || took > 15*time.Second {
				t.Errorf("%s: after %s: %s", lane, took, out)
			}
		}
	})
}

// The other harnesses' check is as it was: one read, the ID they show.
func TestAnotherHarnessModelLineIsReadOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		out, took := e.startShowing(t, "claude-late", "", "  Opus 5.5 · Claude Max\n", 3*time.Second, "--kind", "claude",
			"--model", "claude-opus-5-5")
		if !strings.Contains(out, "; "+noModelLine+"\n") || took > 2*time.Second {
			t.Errorf("after %s: %s", took, out)
		}
	})
}
