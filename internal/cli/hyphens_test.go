package cli

import "testing"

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
