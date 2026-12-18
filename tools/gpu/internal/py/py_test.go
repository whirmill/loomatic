package py

import (
	"fmt"
	"os"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// The expected values are Python 3.15's random.Random(101) and random.Random(2**40 + 5) on the same calls.
func TestRandomIsPythonsMersenneTwister(t *testing.T) {
	r := NewRandom(101)
	got := fmt.Sprint([]string{FloatStr(r.Random()), FloatStr(r.Random()), FloatStr(r.Random())})
	if want := "[0.5811521325045647 0.1947544955341367 0.9652511070611112]"; got != want {
		t.Errorf("random() %s", got)
	}
	var ints []int64
	for range 5 {
		ints = append(ints, r.RandInt(100, 189))
	}
	if got := fmt.Sprint(ints); got != "[145 159 106 184 164]" {
		t.Errorf("randint %s", got)
	}
	choice := []string{"a", "b", "c"}[r.Choice(3)]
	line := fmt.Sprint(choice, " ", FloatStr(r.Uniform(-1.5, 2.5)), " ", FloatStr(r.Gauss(0, 0.4)), " ",
		FloatStr(r.Gauss(0, 0.4)))
	if line != "a 0.9081713325290752 0.4005954017095803 -0.22838514654150704" {
		t.Errorf("choice/uniform/gauss %s", line)
	}
	x := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	r.Shuffle(len(x), func(i, j int) { x[i], x[j] = x[j], x[i] })
	if got := fmt.Sprint(x); got != "[8 9 6 4 1 2 0 7 5 3]" {
		t.Errorf("shuffle %s", got)
	}
	if got := fmt.Sprint(r.Sample(100, 19)); got != "[98 68 46 24 60 41 30 81 51 54 26 8 55 59 38 27 14 83 79]" {
		t.Errorf("sample (set) %s", got)
	}
	if got := fmt.Sprint(r.Sample(10, 5)); got != "[5 4 6 7 3]" {
		t.Errorf("sample (pool) %s", got)
	}
	if got := FloatStr(NewRandom(1<<40 + 5).Random()); got != "0.5043802970418443" {
		t.Errorf("two-word seed %s", got)
	}
}

// The expected strings are Python's format() of the same values and specs.
func TestFormatIsPythons(t *testing.T) {
	for _, test := range []struct {
		value any
		spec  string
		want  string
	}{
		{4242, ">10", "      4242"},
		{"A100 SXM4", "14", "A100 SXM4     "},
		{12.8, ">5", " 12.8"},
		{5.5, ">7.3f", "  5.500"},
		{2000.0, ">8.0f", "    2000"},
		{2.5, ">8.0f", "       2"},
		{72, "g", "72"},
		{2.0, "g", "2"},
		{1234567.0, "g", "1.23457e+06"},
		{0.0001, "g", "0.0001"},
		{0.00001, "g", "1e-05"},
		{true, ">4", "   1"},
		{true, "", "True"},
		{0.4567, "5.0f", "    0"},
		{0.12083, ".2%", "12.08%"},
		{1234567, ",", "1,234,567"},
		{-3.14159, "+.2f", "-3.14"},
		{3.14159, "+.2f", "+3.14"},
		{"ab", "^6", "  ab  "},
		{"abcdef", ".3", "abc"},
		{7, "03d", "007"},
		{-7, "04d", "-007"},
		{1.5, ".1", "2e+00"},
		{1.5, ".3", "1.5"},
	} {
		if got := Format(test.value, test.spec); got != test.want {
			t.Errorf("format(%v, %q) = %q, want %q", test.value, test.spec, got, test.want)
		}
	}
	if err := Catch(func() { Format(nil, ">10") }); err == nil || err.Error() != "unsupported format string passed to NoneType.__format__" {
		t.Errorf("None: %v", err)
	}
	if got := Round(2.675, 2); got != 2.67 {
		t.Errorf("round(2.675, 2) = %v", got)
	}
	if got := RoundInt(2.5); got != 2 {
		t.Errorf("round(2.5) = %v", got)
	}
}

func TestTextHelpersArePythons(t *testing.T) {
	for text, want := range map[string]string{"": "''", "abc": "abc", "a b": "'a b'", "it's": `'it'"'"'s'`,
		"--flag=1,2": "--flag=1,2", "é": "'é'"} {
		if got := Quote(text); got != want {
			t.Errorf("Quote(%q) = %q, want %q", text, got, want)
		}
	}
	for _, test := range []struct {
		name, pattern string
		want          bool
	}{
		{"model-00001.safetensors", "*.safetensors", true}, {"a/b.json", "*.json", true}, {"x.md", "*.json", false},
		{"q4.gguf", "q?.gguf", true}, {"Q4.gguf", "[qr]4.gguf", false}, {"r4.gguf", "[!q]4.gguf", true},
		{"[x", "[x", true},
	} {
		if got := FNMatch(test.name, test.pattern); got != test.want {
			t.Errorf("fnmatch(%q, %q) = %v", test.name, test.pattern, got)
		}
	}
	if got := fmt.Sprintf("%q", SplitLines("a\r\nb\rc\n\nd")); got != `["a" "b" "c" "" "d"]` {
		t.Errorf("splitlines %s", got)
	}
	if got := Slice("héllo", -3, NoEnd); got != "llo" {
		t.Errorf("slice %s", got)
	}
}
