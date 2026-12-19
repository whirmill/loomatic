package gitff

// test_git_ff_default.py, Rex: a block in the checkout holds it, the caller's own does not, an unreachable Rex is a
// note, no Rex is silent, and rex_path.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

type obj = map[string]any

// test_a_rex_block_in_the_checkout_holds_it_like_a_pane
func TestARexBlockInTheCheckoutHoldsItLikeAPane(t *testing.T) {
	f := newFixture(t)
	before := f.git("rev-parse", "HEAD")
	f.advance(1)
	sub := filepath.Join(f.clone, "sub dir")
	f.installRex("", obj{"blocks": []any{rexBlock("block:01a1-api", "api", ""), rexBlock("block:01a1-away", "shell", ""),
		rexBlock("block:01a1-fresh", "shell", ""), rexBlock("block:01a1-plain", "", "")},
		"pwd": obj{"block:01a1-api": obj{"pwd": strings.ReplaceAll("file://mac.local"+sub, " ", "%20"),
			"owner": obj{"pid": 42, "name": "zsh"}},
			"block:01a1-away":  obj{"pwd": "file://mac.local" + f.home},
			"block:01a1-plain": obj{"pwd": f.clone}}}) // block:01a1-fresh: {} (none yet)
	want(t, f.run(f.clone), "~/Sources/o/r: skipped (in use by rex block block:01a1-api (api), "+
		"rex block block:01a1-plain; --force updates anyway)\n")
	want(t, f.git("rev-parse", "origin/main"), before) // not even fetched
	calls := f.rexCalls()
	if !slices.Equal(calls[0], []string{"--autostart=false", "ls", "--json"}) ||
		!slices.Equal(calls[1], []string{"--autostart=false", "block", "ls", "-s", "session:01", "--json", "--short=false"}) {
		t.Fatalf("calls %v", calls)
	}
	var called []string
	for _, call := range calls[2:] {
		called = append(called, call[4])
	}
	slices.Sort(called)
	if !slices.Equal(called, []string{"block:01a1-api", "block:01a1-away", "block:01a1-fresh", "block:01a1-plain"}) {
		t.Fatalf("pwd calls %v", called)
	}
	for _, call := range calls {
		if call[0] != "--autostart=false" { // never starts a server
			t.Fatalf("call %v", call)
		}
	}
	// Herdr panes and Rex blocks are listed together; --force asks neither.
	f.writePanes([]map[string]any{{"pane_id": "w1:p3", "cwd": f.clone}})
	contain(t, f.run(f.clone), "(in use by pane w1:p3, rex block block:01a1-api (api), rex block block:01a1-plain;")
	f.rexCalls()
	contain(t, f.run("--force", f.clone), "main fast-forwarded 1 commit")
	if calls := f.rexCalls(); len(calls) != 0 {
		t.Fatalf("--force asked Rex: %v", calls)
	}
}

// test_the_callers_own_block_other_kinds_and_failed_calls_do_not_count
func TestTheCallersOwnBlockOtherKindsAndFailedCallsDoNotCount(t *testing.T) {
	f := newFixture(t)
	f.advance(1)
	f.installRex("", obj{"blocks": []any{rexBlock("block:01a1-me", "shell", ""), rexBlock("block:01a1-gone", "shell", ""),
		rexBlock("block:01a1-web", "shell", "com.superlogical.browser")},
		"pwd": obj{"block:01a1-me": obj{"pwd": f.clone}, "block:01a1-gone": obj{"exit": 3},
			"block:01a1-web": obj{"pwd": f.clone}}})
	want(t, f.tool("", []string{f.clone}, "REX_BLOCK=block:01a1-me").stdout,
		"~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
	if logged, _ := json.Marshal(f.rexCalls()); strings.Contains(string(logged), "block:01a1-web") {
		t.Fatal("a block that is not a terminal got a pwd call")
	}
	// Without the caller's REX_BLOCK the same block holds the checkout.
	f.advance(1)
	contain(t, f.run(f.clone), "(in use by rex block block:01a1-me (shell);")
}

// test_an_unreachable_rex_is_a_note_never_a_hold
func TestAnUnreachableRexIsANoteNeverAHold(t *testing.T) {
	f := newFixture(t)
	head := f.advance(1)
	f.installRex("", obj{"exit": 4}) // rex: the server could not be reached
	done := f.tool("", []string{f.clone})
	if done.code != 0 {
		t.Fatalf("exit %d: %s", done.code, done.stderr)
	}
	want(t, done.stdout, "~/Sources/o/r: main fast-forwarded 1 commit (origin/main); note: Rex did not "+
		"answer (the Rex server could not be reached), its blocks not counted\n")
	want(t, f.git("rev-parse", "HEAD"), head)
	if calls := f.rexCalls(); len(calls) != 1 {
		t.Fatalf("calls %v", calls)
	}
	for _, c := range []struct {
		state  obj
		reason string
	}{{obj{"ls": "not json"}, "rex block ls output unreadable"}, {obj{"ls": "[]", "exit": 1}, "rex ls exit 1"}} {
		f.rex(c.state)
		contain(t, f.run(f.clone), "main up to date (origin/main); note: Rex did not answer ("+c.reason+
			"), its blocks not counted")
	}
	// Rex stops answering midway: the blocks it already reported still hold the checkout.
	f.rex(obj{"blocks": []any{rexBlock("block:01a1-in", "shell", ""), rexBlock("block:01a1-lost", "shell", ""),
		rexBlock("block:01a1-late", "shell", "")},
		"pwd": obj{"block:01a1-in": obj{"pwd": f.clone}, "block:01a1-lost": obj{"exit": 4}}})
	contain(t, f.run(f.clone), "skipped (in use by rex block block:01a1-in (shell); --force updates anyway); note: "+
		"Rex did not answer (the Rex server could not be reached), its blocks not counted")
	if logged, _ := json.Marshal(f.rexCalls()); strings.Contains(string(logged), "block:01a1-late") {
		t.Fatal("asked a block after Rex stopped answering")
	}
	f.rex(obj{"exit": 4})
	// A Herdr pane still holds the checkout; the note rides along.
	f.advance(1)
	f.writePanes([]map[string]any{{"pane_id": "w1:p3", "cwd": f.clone}})
	contain(t, f.run(f.clone), "skipped (in use by pane w1:p3; --force updates anyway); note: Rex did not answer")
	// A checkout skipped before the in-use check never asks Rex, so it carries no note.
	f.git("switch", "-q", "-c", "feat/y")
	f.rexCalls()
	want(t, f.run(f.clone), "~/Sources/o/r: skipped (on branch feat/y, default main)\n")
	if calls := f.rexCalls(); len(calls) != 0 {
		t.Fatalf("calls %v", calls)
	}
}

// test_no_rex_installed_is_silent_and_rex_bin_dir_is_the_fallback
func TestNoRexInstalledIsSilentAndRexBinDirIsTheFallback(t *testing.T) {
	f := newFixture(t)
	f.advance(1)
	shim := filepath.Join(f.home, ".local/bin/rex")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(shim, []byte("#!/bin/sh\necho 'rex: no Rex CLI found' >&2\nexit 127\n"), 0o755) // the managed shim
	want(t, f.run(f.clone), "~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
	os.Remove(shim)
	rexBin := filepath.Join(f.base, "rex bin")
	f.installRex(rexBin, obj{"blocks": []any{rexBlock("block:01a1-x", "shell", "")},
		"pwd": obj{"block:01a1-x": obj{"pwd": f.clone}}})
	f.advance(1)
	contain(t, f.tool("", []string{f.clone}, "REX_BIN_DIR="+rexBin).stdout, "in use by rex block block:01a1-x")
	contain(t, f.run(f.clone), "main fast-forwarded 1 commit") // no CLI resolves
}

// test_rex_path_reads_urls_and_plain_paths
func TestRexPathReadsURLsAndPlainPaths(t *testing.T) {
	decode := func(text string) any {
		value, err := pyjson.Loads(text)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	for text, expected := range map[string]string{
		`{"pwd": "file://mac.local/Users/me/My%20src", "owner": null}`: "/Users/me/My src",
		`{"pwd": "file:///srv/x"}`:                                     "/srv/x",
		`{"pwd": "/srv/plain"}`:                                        "/srv/plain",
		`"file://h/srv/bare"`:                                          "/srv/bare",
	} {
		if got := rexPath(decode(text)); got != expected {
			t.Errorf("rexPath(%s) = %q, want %q", text, got, expected)
		}
	}
	for _, empty := range []string{`{}`, `{"pwd": ""}`, `null`, `[]`, `{"pwd": "relative/dir"}`,
		`{"owner": {"pid": 1, "name": "zsh"}}`} {
		if got := rexPath(decode(empty)); got != "" {
			t.Errorf("rexPath(%s) = %q, want none", empty, got)
		}
	}
}
