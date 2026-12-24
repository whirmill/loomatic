package forgetask

import (
	"encoding/json"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestBodyClosingNumbersReadsOnlyWhatGitHubWouldLink(t *testing.T) {
	none := []int(nil)
	for name, c := range map[string]struct {
		body string
		want []int
	}{
		"punctuation ends the number": {"Closes #7. (fixes #8), Resolves #9", []int{7, 8, 9}},
		"letters after the number":    {"Closes #123abc and resolves o/r#8x", none},
		"underscore after the number": {"Fixes #7_old", none},
		"zero":                        {"Closes #0, fixes #07", none},
		"tab and colon":               {"Closes:\t#7", []int{7}},
		"this repository qualified":   {"fixes O/R#8 closes other/repo#9", []int{8}},

		"heading then the number":    {"## Fixes\n\n#7 is tracked separately", none},
		"colon then the next line":   {"What this fixes:\n#7", none},
		"CRLF between them":          {"Fixes:\r\n#7", none},
		"same line in a CRLF body":   {"Work.\r\nCloses #7\r\n", []int{7}},
		"backtick fence":             {"```\nCloses #7\n```\n", none},
		"tilde fence with an info":   {"~~~sh\nCloses #7\n~~~\n", none},
		"CRLF fence":                 {"```\r\nCloses #7\r\n```\r\nCloses #8\r\n", []int{8}},
		"after a fence":              {"```\nx\n```\nCloses #8", []int{8}},
		"unclosed fence":             {"```\nCloses #7", none},
		"shorter run does not close": {"````\n```\nCloses #7\n````\nCloses #8", []int{8}},
		"other character":            {"```\n~~~\nCloses #7\n```", none},
		"indented run is content":    {"```\n    ```\nCloses #7\n```\nCloses #8", []int{8}},
		"fence in a list item":       {"- ```\n  Closes #7\n  ```\nCloses #8", []int{8}},
		"fence under a list item":    {"1. step\n\n    ```\n    Closes #7\n    ```\n", none},
		"fence in a quote":           {"> ```\n> Closes #7\n> ```\n", none},
		"the quote ends its fence":   {"> ```\n> x\n\nCloses #8", []int{8}},
		"emphasis is no list marker": {"**```**\nCloses #8", []int{8}},
		"inline triple backticks":    {"```foo``` Closes #8", []int{8}},

		"inline code":                  {"write `Fixes #7` to close", none},
		"double backticks":             {"``a ` Fixes #7``", none},
		"code over two lines":          {"`a\nCloses #7\nb`", none},
		"between two code spans":       {"`a`\nCloses #8\n`b`", []int{8}},
		"unmatched backtick":           {"a ` b Closes #8", []int{8}},
		"escaped backticks":            {"\\`Closes #8\\`", []int{8}},
		"a blank line ends a span":     {"a ` b\n\nCloses #8\n\nc ` d", []int{8}},
		"a list item ends a span":      {"- a ` b\n- Closes #8\n- c ` d", []int{8}},
		"a heading ends a span":        {"a ` b\n## Closes #8\nc ` d", []int{8}},
		"code does not join the words": {"Closes `x` #7", none},

		"comment":                    {"<!-- Closes #7 -->", none},
		"comment over lines":         {"<!--\nCloses #7\n-->\nCloses #8", []int{8}},
		"unclosed comment block":     {"  <!-- template\nCloses #7", none},
		"unclosed comment in a line": {"an arrow <!-- here\nCloses #8", []int{8}},
		"empty comment":              {"<!--> Closes #8", []int{8}},
		"after a comment":            {"<!-- a -->Closes #8<!-- b -->", []int{8}},
		"comment opener in code":     {"`<!--` Closes #8 `-->`", []int{8}},
		"backtick in a comment":      {"<!-- ` --> Closes #8 `", []int{8}},
		"fence in a comment":         {"<!-- ``` -->\nCloses #8", []int{8}},
		"comment opener in a fence":  {"```\n<!--\n```\nCloses #8", []int{8}},

		// Fence indentation is counted in columns, a tab reaching the next multiple of four.
		"tab-indented run is content":     {"```\n\t```\nCloses #7\n```\nCloses #8", []int{8}},
		"space and tab run is content":    {"```\n \t```\nCloses #7\n```\nCloses #8", []int{8}},
		"two tabs in a quote are content": {"> ```\n>\t\t```\n> Closes #7\n> ```\nCloses #8", []int{8}},
		"one tab in a quote closes":       {"> ```\n>\t```\n> Closes #7\n", []int{7}},
		"tab closes under a list item":    {"- ```\n  x\n\t```\nCloses #8", []int{8}},

		// Ambiguous without a block parser: the rest is hidden, a missed Status being the safe failure.
		"indented literal fence":          {"Example:\n\n    ```\n\n```\nCloses #7\n```\n", none},
		"bare fence after a list's fence": {"- ```\n```\nCloses #7\n```\n", none},
		"dedented under a list item":      {"- item\n\n  ```\n```\nCloses #7\n```\n", none},
		"prose opener, arrow in a fence":  {"an arrow <!-- here\n\n```\na --> b\nCloses #7\n```\n", none},
		"prose opener, arrow in a tilde":  {"an arrow <!-- here\n~~~\na --> b\nCloses #7\n~~~\n", none},

		"unindented line ends a list's fence": {"- ```\nfoo\n  ```\nCloses #7\n  ```\n", none},
		"indented opener, arrow in a fence":   {"Example:\n\n    <!--\n\n```\na --> b\nCloses #7\n```\n", none},
		"comment block may hold a fence":      {"<!--\n```\n-->\nCloses #8", []int{8}},

		"indented literal fence in a quote": {"> Example:\n>\n>     ```\n>\n> ```\n> Closes #7\n> ```\n", none},
		"bare fence after a quoted list's":  {"> - ```\n> ```\n> Closes #7\n> ```\n", none},
		"a quote marker may drop its space": {"> ```\n>```\n> Closes #7", []int{7}},
		"raw HTML pre":                      {"<pre>\nCloses #7\n</pre>\n", none},
		"raw HTML code":                     {"see <CODE class=\"x\">Closes #7</CODE>", none},
		"a tag named in inline code":        {"`<pre>` Closes #8", []int{8}},
		"another tag":                       {"<predicate> Closes #8", []int{8}},

		// Indented code.
		"indented code block":       {"Example:\n\n    Closes #7\n\nCloses #8", []int{8}},
		"tab-indented code block":   {"Example:\n\n\tCloses #7\n", none},
		"spaces and tab indented":   {"Example:\n\n  \tCloses #7\n", none},
		"indented code in a quote":  {">     Closes #7\n", none},
		"indented nested list line": {"- a\n    - Closes #7\n", none},
		"three spaces are no code":  {"   Closes #7", []int{7}},
		"quoted text is read":       {"> Closes #7", []int{7}},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(map[string]string{"body": c.body})
			must(t, err)
			pr, err := jsonvalue.Decode(data)
			must(t, err)
			equal(t, bodyClosingNumbers(&Repo{Slug: "o/r"}, pr), c.want, c.body)
		})
	}
}
