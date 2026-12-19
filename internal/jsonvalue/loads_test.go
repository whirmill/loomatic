package jsonvalue

import "testing"

// The messages are Python 3.15's str(json.JSONDecodeError) for the same documents (json.loads).
func TestLoadsFailsAsPythonDoes(t *testing.T) {
	for _, test := range []struct{ text, want string }{
		{"", "Expecting value: line 1 column 1 (char 0)"},
		{" ", "Expecting value: line 1 column 2 (char 1)"},
		{"{", "Expecting property name enclosed in double quotes: line 1 column 2 (char 1)"},
		{`{"a"`, "Expecting ':' delimiter: line 1 column 5 (char 4)"},
		{`{"a":`, "Expecting value: line 1 column 6 (char 5)"},
		{`{"a":1`, "Expecting ',' delimiter: line 1 column 7 (char 6)"},
		{`{"a":1,}`, "Illegal trailing comma before end of object: line 1 column 7 (char 6)"},
		{"[1,]", "Illegal trailing comma before end of array: line 1 column 3 (char 2)"},
		{"[1 2]", "Expecting ',' delimiter: line 1 column 4 (char 3)"},
		{`{"a" 1}`, "Expecting ':' delimiter: line 1 column 6 (char 5)"},
		{"{1:2}", "Expecting property name enclosed in double quotes: line 1 column 2 (char 1)"},
		{`"abc`, "Unterminated string starting at: line 1 column 1 (char 0)"},
		{`"a\qb"`, "Invalid \\escape: line 1 column 3 (char 2)"},
		{"\"a\x01\"", "Invalid control character at: line 1 column 3 (char 2)"},
		{"tru", "Expecting value: line 1 column 1 (char 0)"},
		{"01", "Extra data: line 1 column 2 (char 1)"},
		{"1 2", "Extra data: line 1 column 3 (char 2)"},
		{"-", "Expecting value: line 1 column 1 (char 0)"},
		{"[1,2", "Expecting ',' delimiter: line 1 column 5 (char 4)"},
		{"\n\n  x", "Expecting value: line 3 column 3 (char 4)"},
		{`{"a":1 "b":2}`, "Expecting ',' delimiter: line 1 column 8 (char 7)"},
		{`"\u12"`, "Invalid \\uXXXX escape: line 1 column 3 (char 2)"},
		{"[", "Expecting value: line 1 column 2 (char 1)"},
		{"{,}", "Expecting property name enclosed in double quotes: line 1 column 2 (char 1)"},
		{"1.", "Extra data: line 1 column 2 (char 1)"},
		{".5", "Expecting value: line 1 column 1 (char 0)"},
		{"é x", "Expecting value: line 1 column 1 (char 0)"},
		{`["é", x]`, "Expecting value: line 1 column 7 (char 6)"},
	} {
		_, err := Loads(test.text)
		if err == nil || err.Error() != test.want {
			t.Errorf("Loads(%q) = %v, want %q", test.text, err, test.want)
		}
	}
}

func TestLoadsReadsWhatPythonReads(t *testing.T) {
	value, err := Loads(` {"a": [NaN, -Infinity, 1.5e3, 7, "😀é"], "a": {"b": null}, "c": true} `)
	if err != nil {
		t.Fatal(err)
	}
	if got := Repr(value); got != "{'a': {'b': None}, 'c': True}" {
		t.Errorf("repr %s", got)
	}
	list, _ := Loads(`[NaN, -Infinity, 1.5e3, 7, "😀é", "\ud800"]`)
	if got := Repr(list); got != "[nan, -inf, 1500.0, 7, '😀é', '�']" {
		t.Errorf("repr %s", got)
	}
}
