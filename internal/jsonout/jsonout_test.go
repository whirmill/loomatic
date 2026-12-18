package jsonout

import (
	"bytes"
	"math"
	"os"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// The expected outputs are Python 3's json.dumps of the same values (recorded with the arguments named).
func TestMarshalMatchesJSONDumps(t *testing.T) {
	ordered := Object{{"b", []int{1, 2}}, {"a", "x<&>é"}, {"c", map[string]int(nil)}, {"d", []string(nil)}}
	tests := []struct {
		name    string
		value   any
		options Options
		want    string
	}{
		{"json.dumps(v): separators, ensure_ascii, no HTML escaping, nil as empty", ordered, Options{},
			`{"b": [1, 2], "a": "x<&>\u00e9", "c": {}, "d": []}`},
		{"json.dumps(v, indent=2)",
			Object{{"b", []any{1, Object{{"z", nil}}}}, {"a", "é"}, {"c", map[string]any{}}, {"d", []any{}}},
			Options{Indent: 2},
			"{\n  \"b\": [\n    1,\n    {\n      \"z\": null\n    }\n  ],\n  \"a\": \"\\u00e9\",\n  \"c\": {},\n  \"d\": []\n}"},
		{`json.dumps(v, separators=(",", ":"), ensure_ascii=False)`, Object{{"a", []int{1, 2}}, {"b", "é"}},
			Options{Compact: true, UTF8: true}, `{"a":[1,2],"b":"é"}`},
		{"json.dumps(v, ensure_ascii=False)", []string{"é", "\u2028", "😀", "\x7f"}, Options{UTF8: true},
			"[\"é\", \"\u2028\", \"😀\", \"\x7f\"]"},
		{"json.dumps(v): every non-ASCII character escaped, a surrogate pair above U+FFFF",
			[]string{"é", "\u2028", "😀", "\x7f", "\b\f\n\t\x01"}, Options{},
			`["\u00e9", "\u2028", "\ud83d\ude00", "\u007f", "\b\f\n\t\u0001"]`},
		{"map keys sorted (sort_keys=True)", map[string]int{"b": 1, "a": 2}, Options{}, `{"a": 2, "b": 1}`},
		{"a nil pointer is null", (*int)(nil), Options{}, `null`},
		{"a string holding separators is copied as it is", []string{`a, b: "c"`}, Options{Compact: true},
			`["a, b: \"c\""]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := Marshal(test.value, test.options)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != test.want {
				t.Fatalf("got  %s\nwant %s", got, test.want)
			}
		})
	}
}

type record struct {
	Name  string            `json:"name"`
	Tags  []string          `json:"tags"`
	Meta  map[string]string `json:"meta"`
	Inner *record           `json:"inner,omitempty"`
	Items []record          `json:"items"`
}

func TestNilSlicesAndMapsPrintEmptyWithoutChangingTheValue(t *testing.T) {
	value := record{Name: "x", Items: []record{{Name: "y"}}}
	got, err := Marshal(value, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"name": "x", "tags": [], "meta": {}, "items": [{"name": "y", "tags": [], "meta": {}, "items": []}]}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if value.Tags != nil || value.Meta != nil || value.Items[0].Items != nil {
		t.Fatal("Marshal changed the caller's value")
	}
}

func TestFloatPrintsAsPythonRepr(t *testing.T) {
	tests := []struct {
		value float64
		want  string
	}{
		{1.0, "1.0"}, {0.1, "0.1"}, {1e-05, "1e-05"}, {0.0001, "0.0001"}, {1e16, "1e+16"}, {1.5e16, "1.5e+16"},
		{123456789012345.0, "123456789012345.0"}, {-2.5, "-2.5"}, {1e22, "1e+22"}, {3.14159, "3.14159"},
		{100.0, "100.0"}, {math.Copysign(0, -1), "-0.0"}, {0, "0.0"},
	}
	for _, test := range tests {
		if got := PythonFloat(test.value); got != test.want {
			t.Errorf("PythonFloat(%v) = %s, want %s", test.value, got, test.want)
		}
	}
	got, err := Marshal(Object{{"ratio", Float(2)}}, Options{})
	if err != nil || string(got) != `{"ratio": 2.0}` {
		t.Fatalf("got %s, %v", got, err)
	}
	if _, err := Marshal(Float(math.NaN()), Options{}); err == nil {
		t.Fatal("NaN was accepted")
	}
}

func TestWriteEndsWithANewline(t *testing.T) {
	var out bytes.Buffer
	if err := Write(&out, []int{}, Options{}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "[]\n" {
		t.Fatalf("got %q", out.String())
	}
}
