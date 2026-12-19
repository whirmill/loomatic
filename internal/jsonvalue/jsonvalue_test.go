package jsonvalue

import (
	"os"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// The expected outputs are Python 3.14's json.loads, json.dumps, repr and str on the same input.
const document = `{"b": 1, "a": [1.0, 1e21, 0.1, -0, 1E5, 12345678901234567890, 2.5e-7, true, null], "b": "x", ` +
	`"é": {"q": "é\"'<&>\u2028", "e": {}, "l": []}}`

func TestDecodeKeepsOrderAndDumpsAsPython(t *testing.T) {
	value, err := Decode([]byte(document))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		options jsonout.Options
		want    string
	}{
		{jsonout.Options{}, "{\"b\": \"x\", \"a\": [1.0, 1e+21, 0.1, 0, 100000.0, 12345678901234567890, 2.5e-07, true, null], " +
			"\"\\u00e9\": {\"q\": \"\\u00e9\\\"'<&>\\u2028\", \"e\": {}, \"l\": []}}"},
		{jsonout.Options{UTF8: true}, "{\"b\": \"x\", \"a\": [1.0, 1e+21, 0.1, 0, 100000.0, 12345678901234567890, 2.5e-07, " +
			"true, null], \"é\": {\"q\": \"é\\\"'<&>\u2028\", \"e\": {}, \"l\": []}}"},
		{jsonout.Options{Indent: 2, UTF8: true}, "{\n  \"b\": \"x\",\n  \"a\": [\n    1.0,\n    1e+21,\n    0.1,\n    0,\n" +
			"    100000.0,\n    12345678901234567890,\n    2.5e-07,\n    true,\n    null\n  ],\n  \"é\": {\n" +
			"    \"q\": \"é\\\"'<&>\u2028\",\n    \"e\": {},\n    \"l\": []\n  }\n}"},
	} {
		got, err := Dumps(value, test.options)
		if err != nil || got != test.want {
			t.Errorf("%+v: %v\ngot  %q\nwant %q", test.options, err, got, test.want)
		}
	}
	object := value.(*Object)
	if keys := object.Keys(); len(keys) != 3 || keys[0] != "b" || keys[1] != "a" || keys[2] != "é" {
		t.Errorf("keys %q: a repeated key keeps its first place", keys)
	}
	copied := object.Copy().Set("new", 1)
	copied.Delete("b")
	if object.Has("new") || !object.Has("b") || copied.Keys()[0] != "a" || copied.Keys()[2] != "new" {
		t.Errorf("Copy is shallow and separate: %q, %q", object.Keys(), copied.Keys())
	}
	for _, bad := range []string{"{not json", "[1] 2", ""} {
		if _, err := Decode([]byte(bad)); err == nil {
			t.Errorf("%q decoded", bad)
		}
	}
}

func TestReprAndStrAsPython(t *testing.T) {
	for _, test := range []struct {
		value     any
		repr, str string
	}{
		{"it's", `"it's"`, "it's"},
		{`say "hi"`, `'say "hi"'`, `say "hi"`},
		{`both ' and "`, `'both \' and "'`, `both ' and "`},
		{"tab\tnew\nline\r", `'tab\tnew\nline\r'`, "tab\tnew\nline\r"},
		{"é😀\x00\x7f\u0085\u200b\ud7ff", `'é😀\x00\x7f\x85\u200b\ud7ff'`, "é😀\x00\x7f\u0085\u200b\ud7ff"},
		{`back\slash`, `'back\\slash'`, `back\slash`},
		{nil, "None", "None"},
		{true, "True", "True"},
		{Number("1.5"), "1.5", "1.5"},
		{[]any{Number("1"), "a"}, "[1, 'a']", "[1, 'a']"},
		{NewObject("k", nil), "{'k': None}", "{'k': None}"},
	} {
		if got := Repr(test.value); got != test.repr {
			t.Errorf("repr(%#v) = %s, want %s", test.value, got, test.repr)
		}
		if got := Str(test.value); got != test.str {
			t.Errorf("str(%#v) = %q, want %q", test.value, got, test.str)
		}
	}
}
