package cli

import (
	"slices"
	"testing"
)

// Help text wraps as textwrap does with break_on_hyphens: after a hyphen between letters (two letters before it),
// never in "13k-token".
func buildHyphens() (*Parser, func() string) {
	var prefill []string
	p := New("hyphens", "GPU kit bench: the profile checks against the running instance's OpenAI-compatible "+
		"endpoint (the tunnel), a well-known built-in ~13k-token text, state-of-the-art re-run x-y ab-c-de "+
		"long-hyphenated-word-chain-that-keeps-going.")
	p.Extend(&prefill, "long prompts to prefill, cold then cached (default: a built-in ~13k-token text)", "--prefill").
		Metavar("FILE")
	return p, func() string { return "" }
}

func TestHelpBreaksOnHyphensLikeArgparse(t *testing.T) {
	checkRecorded(t, []recorded{{[]string{"-h"}, 0, "usage: hyphens [-h] [--prefill FILE [FILE ...]]\n\nGPU kit bench: the profile checks against the running instance's OpenAI-\ncompatible endpoint (the tunnel), a well-known built-in ~13k-token text,\nstate-of-the-art re-run x-y ab-c-de long-hyphenated-word-chain-that-keeps-\ngoing.\n\noptions:\n  -h, --help            show this help message and exit\n  --prefill FILE [FILE ...]\n                        long prompts to prefill, cold then cached (default: a\n                        built-in ~13k-token text)\n", ""}}, buildHyphens)
}

// An em-dash ("pass--fail") is a chunk of its own, so a line may end before it, as textwrap's wordsep_re splits it
// (recorded from Python 3.14's argparse at COLUMNS=80).
func buildEmDash() (*Parser, func() string) {
	return New("emdash", "GPU kit eval: the runner scores each task against its checker and reports pass--fail per "+
		"run, a dry-run--no-op mode, then--finally a summary--with medians."), func() string { return "" }
}

func TestHelpBreaksBeforeAnEmDashLikeArgparse(t *testing.T) {
	checkRecorded(t, []recorded{{[]string{"-h"}, 0, "usage: emdash [-h]\n\nGPU kit eval: the runner scores each task against its checker and reports pass\n--fail per run, a dry-run--no-op mode, then--finally a summary--with medians.\n\noptions:\n  -h, --help  show this help message and exit\n", ""}}, buildEmDash)
}

// hyphenChunks is textwrap.TextWrapper()._split_chunks of one word (recorded from Python 3.14).
func TestHyphenChunksMatchTextwrap(t *testing.T) {
	for _, test := range []struct {
		word string
		want []string
	}{
		{"foo--bar", []string{"foo", "--", "bar"}},
		{"foo--", []string{"foo--"}},
		{"--bar", []string{"--bar"}},
		{"a.--b", []string{"a.", "--", "b"}},
		{"x!--y", []string{"x!", "--", "y"}},
		{"1--2", []string{"1", "--", "2"}},
		{"é--ü", []string{"é", "--", "ü"}},
		{"a)--b", []string{"a)--b"}},
		{"foo---bar", []string{"foo", "---", "bar"}},
		{"foo---", []string{"foo---"}},
		{"ab-cd--ef-gh", []string{"ab-", "cd", "--", "ef-", "gh"}},
		{"a--b-cd", []string{"a", "--", "b-cd"}},
		{"_--_", []string{"_", "--", "_"}},
		{"foo--$bar", []string{"foo--$bar"}},
		{"foo-bar--baz-qux", []string{"foo-", "bar", "--", "baz-", "qux"}},
		{"ab--cd--ef", []string{"ab", "--", "cd", "--", "ef"}},
		{"OpenAI-compatible", []string{"OpenAI-", "compatible"}},
		{"13k-token", []string{"13k-token"}},
		{"ab-c-de", []string{"ab-", "c-", "de"}},
		{"x-y", []string{"x-y"}},
	} {
		if got := hyphenChunks(test.word); !slices.Equal(got, test.want) {
			t.Errorf("hyphenChunks(%q) = %q, want %q", test.word, got, test.want)
		}
	}
}
