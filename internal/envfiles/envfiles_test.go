package envfiles

import (
	"os"
	"slices"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		env, template, restricted bool
	}{
		{".env", true, false, false},
		{".env.local", true, false, false},
		{"app.env", true, false, false},
		{".env.example", true, true, false},
		{".env.local.SAMPLE", true, true, false},
		{".env.template", true, true, false},
		{".env.tpl", true, true, false},
		{".env.dist", true, true, false},
		{"example.env", true, true, false},
		{".env.production", true, false, true},
		{".env.Staging", true, false, true},
		{"api.PROD.env", true, false, true},
		{".envrc", false, false, false},
		{"env", false, false, false},
		{".environment", false, false, false},
		{"notes.txt", false, false, false},
	} {
		got := Classify(tc.name)
		if got.Env != tc.env || got.Template != tc.template || got.Restricted != tc.restricted {
			t.Errorf("Classify(%q) = %+v", tc.name, got)
		}
		if want := tc.env && !tc.template && !tc.restricted; got.Selected() != want {
			t.Errorf("Classify(%q).Selected() = %v", tc.name, got.Selected())
		}
	}
}

func TestOriginName(t *testing.T) {
	for _, tc := range []struct{ url, org, name string }{
		{"git@github.com:acme/widget.git", "acme", "widget"},
		{"https://github.com/acme/widget", "acme", "widget"},
		{"ssh://git@gitlab.example/group/sub/widget.git", "sub", "widget"},
		{"/srv/git/acme/widget.git", "acme", "widget"},
		{"widget", "", ""},
		{"https://host/only", "", ""},
	} {
		if org, name := OriginName(tc.url); org != tc.org || name != tc.name {
			t.Errorf("OriginName(%q) = %q, %q", tc.url, org, name)
		}
	}
}

func TestKeysReadsNamesOnly(t *testing.T) {
	data := []byte("# comment\n\nexport A=1\r\n  B = two\nC=\"multi\nline = not a key\"\nD='x'\nbad key=1\n1X=2\nA=again\nE.F-G=3\nNOEQUALS\n")
	if got, want := Keys(data), []string{"A", "B", "C", "D", "E.F-G"}; !slices.Equal(got, want) {
		t.Fatalf("Keys = %q, want %q", got, want)
	}
	first, second := parse([]byte("A=1\n")), parse([]byte("A=1\nA=2\n"))
	if first.values["A"] == second.values["A"] {
		t.Fatal("the last assignment does not win")
	}
}
