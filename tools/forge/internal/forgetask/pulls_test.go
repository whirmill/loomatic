package forgetask

import (
	"encoding/json"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestIntegratedNumbersReadsOnlyLinkLines(t *testing.T) {
	none := []int(nil)
	for name, c := range map[string]struct {
		body string
		want []int
	}{
		"link on the first line":       {"Refs #469\n\n**Component:** the lane tests.\n", []int{469}},
		"link ending the body":         {"## What\n\nText.\n\nRefs #470\n\n\n \n", []int{470}},
		"first line and last":          {"Closes #7\n\ntext\n\nRefs #8", []int{7, 8}},
		"a run of links ends the body": {"Work.\n\nCloses #7\nFixes #8\nRefs #9\n", []int{7, 8, 9}},
		"every keyword in any case":    {"x\n\nclose #1\nCLOSES #2\nclosed #3\nfix #4\nfixes #5\nfixed #6\nresolve #7\nresolves #8\nResolved #9\nrEFS #10", []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
		"closed tilde fence before":    {"~~~\nx\n~~~\nCloses #7", none},
		"closed comment before":        {"<!-- a -->\n\nCloses #7", none},
		"zero and over range":          {"Closes #12345678901234567890\n\nRefs #0\n\nRefs #98765432109876543210\nRefs #8", []int{8}},
		"leading zero":                 {"Refs #07", none},
		"trailing space":               {"Closes #7 ", none},
		"two spaces":                   {"Closes  #7", none},
		"something after the number":   {"Closes #7.", none},
		"a list item":                  {"- Closes #7", none},
		"the middle of the body":       {"Work.\n\nCloses #7\n\nMore text.", none},
		"the second line":              {"Title\nCloses #7\nText", none},
		"after a leading blank line":   {"\nCloses #7\n\ntext", none},
		"a blank line ends the run":    {"x\n\nRefs #8\n\nCloses #7", []int{7}},

		// Any fence, "<!--" or "<pre" before the ending run skips it, closed or not.
		"four backticks then three":       {"````\n```\nCloses #7", none},
		"backticks then tildes":           {"```\n~~~\nCloses #7", none},
		"unclosed tildes":                 {"~~~\nCloses #7", none},
		"indented unclosed fence":         {" ```\nCloses #7", none},
		"deeply indented unclosed fence":  {"    ```\n\nCloses #7", none},
		"indented unclosed tildes":        {"x\n  ~~~\nCloses #7", none},
		"unclosed comment":                {"<!--\nCloses #7", none},
		"an arrow before an open comment": {"a --> b\n<!--\nCloses #7", none},
		"a stray comment closer":          {"a --> b\n\nCloses #7", []int{7}},
		"unclosed pre":                    {"<pre>\nCloses #7", none},
		"unclosed pre in capitals":        {"<PRE class=\"x\">\nCloses #7", none},
		"pre closed before it opens":      {"</pre>\n<pre>\nCloses #7", none},
		"closed pre before":               {"<pre>x</pre>\n\nCloses #7", none},
		"the first line needs no balance": {"Closes #7\n\n```\n", []int{7}},

		// Shapes that defeated pairing them up.
		"indented run in an open fence":  {"```\n    ```\nCloses #7", none},
		"tab run in an open fence":       {"```\n\t```\nCloses #7", none},
		"literal fence then an open one": {"Example:\n\n    ```\n\n```\nCloses #7", none},
		"fence in a comment, then open":  {"<!--\n```\n-->\n```\nCloses #7", none},
		"fence in a pre, then open":      {"<pre>\n```\n</pre>\n```\nCloses #7", none},
		"info line cannot close":         {"```sh\n```sh\nCloses #7", none},
		"two pairs that do not close":    {"````\n```\n````\n```\nCloses #7", none},
		"the opener named in prose":      {"the `<!--` marker\n\nCloses #7", none},
		"a closing pre alone":            {"a </pre> tag\n\nCloses #7", []int{7}},
		"first line kept beside a fence": {"Closes #7\n\n```\nx\n```\n\nRefs #8", []int{7}},

		// The final review's shapes.
		"fence one space in":            {" ```\n    ```\nCloses #7\n```", none},
		"fence two spaces in":           {"  ```\n    ```\nCloses #7\n```", none},
		"fence three spaces in":         {"   ```\n    ```\nCloses #7\n```", none},
		"fence in a quote, three in":    {">   ```\n>      ```\n> Closes #7\n> ```", none},
		"deeper quote in a fence":       {"> ```\n>> ```\n> Closes #7\n> ```", none},
		"shallower quote after a fence": {">> ```\n>> x\n> ```\n> Closes #7", none},
		"unclosed comment in a quote":   {"> <!--\n> Closes #7", none},
		"unclosed comment in a list":    {"- <!--\n  Closes #7", none},
		"span over an ordered marker":   {"See `Closes #7\n2. end`", none},
		"span ending after a marker":    {"See `foo\n2. Closes #7`", none},
		"span over an indented marker":  {"See `Closes #7\n    - end`", none},
		"span over an indented fence":   {"See `Closes #7\n      ```\nend`", none},
		"tab and two spaces in a quote": {">\t  Closes #7", none},
		"tab and three spaces in quote": {">\t   Closes #7", none},

		// The earlier reviews' shapes and the cases the Markdown reading had.
		"punctuation ends the number":         {"Closes #7. (fixes #8), Resolves #9", none},
		"letters after the number":            {"Closes #123abc and resolves o/r#8x", none},
		"underscore after the number":         {"Fixes #7_old", none},
		"zero":                                {"Closes #0, fixes #07", none},
		"tab and colon":                       {"Closes:\t#7", none},
		"this repository qualified":           {"fixes O/R#8 closes other/repo#9", none},
		"heading then the number":             {"## Fixes\n\n#7 is tracked separately", none},
		"colon then the next line":            {"What this fixes:\n#7", none},
		"CRLF between them":                   {"Fixes:\r\n#7", none},
		"same line in a CRLF body":            {"Work.\r\nCloses #7\r\n", []int{7}},
		"backtick fence":                      {"```\nCloses #7\n```\n", none},
		"tilde fence with an info":            {"~~~sh\nCloses #7\n~~~\n", none},
		"CRLF fence":                          {"```\r\nCloses #7\r\n```\r\nCloses #8\r\n", none},
		"after a fence":                       {"```\nx\n```\nCloses #8", none},
		"unclosed fence":                      {"```\nCloses #7", none},
		"bare CR before fence":                {"x\r```\nCloses #8", none},
		"shorter run does not close":          {"````\n```\nCloses #7\n````\nCloses #8", none},
		"other character":                     {"```\n~~~\nCloses #7\n```", none},
		"indented run is content":             {"```\n    ```\nCloses #7\n```\nCloses #8", none},
		"fence in a list item":                {"- ```\n  Closes #7\n  ```\nCloses #8", none},
		"fence under a list item":             {"1. step\n\n    ```\n    Closes #7\n    ```\n", none},
		"fence in a quote":                    {"> ```\n> Closes #7\n> ```\n", none},
		"the quote ends its fence":            {"> ```\n> x\n\nCloses #8", []int{8}},
		"emphasis is no list marker":          {"**```**\nCloses #8", []int{8}},
		"inline triple backticks":             {"```foo``` Closes #8", none},
		"inline code":                         {"write `Fixes #7` to close", none},
		"double backticks":                    {"``a ` Fixes #7``", none},
		"code over two lines":                 {"`a\nCloses #7\nb`", none},
		"between two code spans":              {"`a`\nCloses #8\n`b`", none},
		"unmatched backtick":                  {"a ` b Closes #8", none},
		"escaped backticks":                   {"\\`Closes #8\\`", none},
		"a blank line ends a span":            {"a ` b\n\nCloses #8\n\nc ` d", none},
		"a list item ends a span":             {"- a ` b\n- Closes #8\n- c ` d", none},
		"a heading ends a span":               {"a ` b\n## Closes #8\nc ` d", none},
		"code does not join the words":        {"Closes `x` #7", none},
		"comment":                             {"<!-- Closes #7 -->", none},
		"comment over lines":                  {"<!--\nCloses #7\n-->\nCloses #8", none},
		"unclosed comment block":              {"  <!-- template\nCloses #7", none},
		"unclosed comment in a line":          {"an arrow <!-- here\nCloses #8", none},
		"empty comment":                       {"<!--> Closes #8", none},
		"after a comment":                     {"<!-- a -->Closes #8<!-- b -->", none},
		"comment opener in code":              {"`<!--` Closes #8 `-->`", none},
		"backtick in a comment":               {"<!-- ` --> Closes #8 `", none},
		"fence in a comment":                  {"<!-- ``` -->\nCloses #8", none},
		"comment opener in a fence":           {"```\n<!--\n```\nCloses #8", none},
		"tab-indented run is content":         {"```\n\t```\nCloses #7\n```\nCloses #8", none},
		"space and tab run is content":        {"```\n \t```\nCloses #7\n```\nCloses #8", none},
		"two tabs in a quote are content":     {"> ```\n>\t\t```\n> Closes #7\n> ```\nCloses #8", []int{8}},
		"one tab in a quote closes":           {"> ```\n>\t```\n> Closes #7\n", none},
		"tab closes under a list item":        {"- ```\n  x\n\t```\nCloses #8", none},
		"indented literal fence":              {"Example:\n\n    ```\n\n```\nCloses #7\n```\n", none},
		"bare fence after a list's fence":     {"- ```\n```\nCloses #7\n```\n", none},
		"dedented under a list item":          {"- item\n\n  ```\n```\nCloses #7\n```\n", none},
		"prose opener, arrow in a fence":      {"an arrow <!-- here\n\n```\na --> b\nCloses #7\n```\n", none},
		"prose opener, arrow in a tilde":      {"an arrow <!-- here\n~~~\na --> b\nCloses #7\n~~~\n", none},
		"unindented line ends a list's fence": {"- ```\nfoo\n  ```\nCloses #7\n  ```\n", none},
		"indented opener, arrow in a fence":   {"Example:\n\n    <!--\n\n```\na --> b\nCloses #7\n```\n", none},
		"comment block may hold a fence":      {"<!--\n```\n-->\nCloses #8", none},
		"indented literal fence in a quote":   {"> Example:\n>\n>     ```\n>\n> ```\n> Closes #7\n> ```\n", none},
		"bare fence after a quoted list's":    {"> - ```\n> ```\n> Closes #7\n> ```\n", none},
		"a quote marker may drop its space":   {"> ```\n>```\n> Closes #7", none},
		"raw HTML pre":                        {"<pre>\nCloses #7\n</pre>\n", none},
		"raw HTML code":                       {"see <CODE class=\"x\">Closes #7</CODE>", none},
		"a tag named in inline code":          {"`<pre>` Closes #8", none},
		"another tag":                         {"<predicate> Closes #8", none},
		"indented code block":                 {"Example:\n\n    Closes #7\n\nCloses #8", []int{8}},
		"tab-indented code block":             {"Example:\n\n\tCloses #7\n", none},
		"spaces and tab indented":             {"Example:\n\n  \tCloses #7\n", none},
		"indented code in a quote":            {">     Closes #7\n", none},
		"indented nested list line":           {"- a\n    - Closes #7\n", none},
		"three spaces are no code":            {"   Closes #7", none},
		"quoted text is read":                 {"> Closes #7", none},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(map[string]any{"body": c.body, "closingIssuesReferences": []any{}})
			must(t, err)
			pr, err := jsonvalue.Decode(data)
			must(t, err)
			equal(t, integratedNumbers(&Repo{Slug: "o/r"}, pr), c.want, c.body)
		})
	}
}

// The bodies forge-task open itself writes are read.
func TestIntegratedNumbersReadsTheLinkOpenWrites(t *testing.T) {
	for _, c := range []struct {
		outcome string
		flags   []string
		want    []int
	}{
		{"## Outcome\n\nDo it.\n", nil, []int{7}},
		{"## Outcome\n\nDo it.\n", []string{"--closes"}, []int{7}},
		{"## Outcome\n\n```\nx\n```\n", nil, []int{7}}, // read although a fence follows: the link is first
	} {
		f := newFixture(t)
		f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
		args := []string{"open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(c.outcome)}
		code(t, f.runTool(append(args, c.flags...)...), 0)
		data, err := json.Marshal(map[string]any{"body": f.state()["prs"].(jsonMap)["20"].(jsonMap)["body"],
			"closingIssuesReferences": []any{}})
		must(t, err)
		pr, err := jsonvalue.Decode(data)
		must(t, err)
		equal(t, integratedNumbers(&Repo{Slug: "o/r"}, pr), c.want, c.outcome, c.flags)
	}
}
