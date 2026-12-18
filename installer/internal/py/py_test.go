package py

import (
	"os"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// The expected outputs are Python 3's json.loads, json.dumps, repr and tomllib.loads on the same input.
const document = `{"b": 1, "a": [1.0, 1e21, 0.1, -0, 1E5, 12345678901234567890, 2.5e-7, true, null, NaN, -Infinity], ` +
	`"b": "x", "é": {"q": "é\"'<&>\u2028\ud83d\ude00\u007f", "e": {}, "l": []}}`

func TestLoadsKeepsOrderAndDumpsAsPython(t *testing.T) {
	value, err := Loads(document)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		options DumpOptions
		want    string
	}{
		{DumpOptions{}, `{"b": "x", "a": [1.0, 1e+21, 0.1, 0, 100000.0, 12345678901234567890, 2.5e-07, true, null, NaN, ` +
			`-Infinity], "\u00e9": {"q": "\u00e9\"'<&>\u2028\ud83d\ude00\u007f", "e": {}, "l": []}}`},
		{DumpOptions{Indent: 2, UTF8: true}, "{\n  \"b\": \"x\",\n  \"a\": [\n    1.0,\n    1e+21,\n    0.1,\n    0,\n" +
			"    100000.0,\n    12345678901234567890,\n    2.5e-07,\n    true,\n    null,\n    NaN,\n    -Infinity\n  ],\n" +
			"  \"é\": {\n    \"q\": \"é\\\"'<&>\u2028😀\x7f\",\n    \"e\": {},\n    \"l\": []\n  }\n}"},
		{DumpOptions{Indent: 2, SortKeys: true}, "{\n  \"a\": [\n    1.0,\n    1e+21,\n    0.1,\n    0,\n    100000.0,\n" +
			"    12345678901234567890,\n    2.5e-07,\n    true,\n    null,\n    NaN,\n    -Infinity\n  ],\n  \"b\": \"x\",\n" +
			"  \"\\u00e9\": {\n    \"e\": {},\n    \"l\": [],\n    \"q\": \"\\u00e9\\\"'<&>\\u2028\\ud83d\\ude00\\u007f\"\n  }\n}"},
	} {
		got, err := Dumps(value, test.options)
		if err != nil || got != test.want {
			t.Errorf("%+v: %v\ngot  %q\nwant %q", test.options, err, got, test.want)
		}
	}
	want := `{'b': 'x', 'a': [1.0, 1e+21, 0.1, 0, 100000.0, 12345678901234567890, 2.5e-07, True, None, nan, -inf], ` +
		`'é': {'q': 'é"\'<&>\u2028😀\x7f', 'e': {}, 'l': []}}`
	if got := Repr(value); got != want {
		t.Errorf("repr\ngot  %q\nwant %q", got, want)
	}
}

func TestLoadsRefusesAsPython(t *testing.T) {
	for text, want := range map[string]string{
		`{"a": 1,}`:       "Illegal trailing comma before end of object: line 1 column 8 (char 7)",
		`[1,]`:            "Illegal trailing comma before end of array: line 1 column 3 (char 2)",
		`{"a" 1}`:         "Expecting ':' delimiter: line 1 column 6 (char 5)",
		``:                "Expecting value: line 1 column 1 (char 0)",
		`{"a": 1} x`:      "Extra data: line 1 column 10 (char 9)",
		"\"\x01\"":        "Invalid control character at: line 1 column 2 (char 1)",
		"{\n \"a\": tru}": "Expecting value: line 2 column 7 (char 8)",
	} {
		if _, err := Loads(text); err == nil || err.Error() != want {
			t.Errorf("%q: got %v, want %q", text, err, want)
		}
	}
}

func TestLoadsTOMLKeepsTheDocumentOrder(t *testing.T) {
	value, err := LoadsTOML(`
z = 1
a = { y = 1, b = 2, nested = { q = 1, c = 2 } }
[[arr]]
k2 = 1
k1 = 2
[arr.sub]
s2 = 1
s1 = 2
[[arr]]
k3 = 3
k0 = 4
[t.u]
x = 1
[t]
w = 2
list = [{ b = 1, a = 2 }, { a = 1, b = 2, c = { y = 1, x = 2 } }]
`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"z": 1, "a": {"y": 1, "b": 2, "nested": {"q": 1, "c": 2}}, "arr": [{"k2": 1, "k1": 2, "sub": {"s2": 1, ` +
		`"s1": 2}}, {"k3": 3, "k0": 4}], "t": {"u": {"x": 1}, "w": 2, "list": [{"b": 1, "a": 2}, {"a": 1, "b": 2, ` +
		`"c": {"y": 1, "x": 2}}]}}`
	if got := MustDumps(value, DumpOptions{}); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if _, err := LoadsTOML("a = "); err == nil {
		t.Error("invalid TOML was read")
	}
}

func TestEqualIsPythonEquality(t *testing.T) {
	one, _ := Loads(`{"a": [1, true, 1.0], "b": {"x": null}}`)
	two, _ := Loads(`{"b": {"x": null}, "a": [1.0, 1, 1]}`)
	if !Equal(one, two) {
		t.Error("dicts equal in another order compared unequal")
	}
	three, _ := Loads(`{"b": {"x": null}, "a": [1.0, 1, 2]}`)
	if Equal(one, three) || Equal("1", int64(1)) || Equal(nil, false) || !Equal([]string{"a"}, []any{"a"}) {
		t.Error("Equal differs from ==")
	}
	if Truthy(NewObject()) || Truthy([]any{}) || Truthy("") || Truthy(int64(0)) || !Truthy("x") {
		t.Error("Truthy differs from bool()")
	}
}

func TestTOMLDatesAreIsoformatted(t *testing.T) {
	value, err := LoadsTOML("a=1979-05-27T07:32:00Z\nb=1979-05-27T00:32:00.5-07:00\nc=07:32:00\nd=1979-05-27\n" +
		"e=1979-05-27T07:32:00.123456789")
	if err != nil {
		t.Fatal(err)
	}
	// Python: {k: v.isoformat() for k, v in tomllib.loads(...).items()}
	want := map[string]string{"a": "1979-05-27T07:32:00+00:00", "b": "1979-05-27T00:32:00.500000-07:00",
		"c": "07:32:00", "d": "1979-05-27", "e": "1979-05-27T07:32:00.123456"}
	for key, text := range want {
		if got := value.Value(key).(Datetime).Text; got != text {
			t.Errorf("%s: %q, want %q", key, got, text)
		}
	}
}
