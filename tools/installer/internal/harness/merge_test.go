package harness

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// test_settings_merge.py: the settings merger's shared primitives every harness installer's merge relies on.

const secret = "opaque-fixture-value"

func load(t *testing.T, text string) *py.Object {
	t.Helper()
	value, err := py.Loads(text)
	if err != nil {
		t.Fatal(err)
	}
	return value.(*py.Object)
}

func same(t *testing.T, got any, want string) {
	t.Helper()
	expected, err := py.Loads(want)
	if err != nil {
		t.Fatal(err)
	}
	if !py.Equal(got, expected) {
		t.Errorf("got %s, want %s", py.Repr(got), want)
	}
}

func TestObjectsMergeAtEveryDepthAndOtherValuesReplaceWhole(t *testing.T) {
	local := load(t, `{"tools": {"check": {"x": 1, "enabled": false}, "other": {"y": 2}}, "list": [1, 2, 3], "mine": true}`)
	managed := load(t, `{"tools": {"check": {"enabled": true}}, "list": [9], "new": {"a": {"b": 1}}}`)
	if err := DeepMerge(local, managed, ""); err != nil {
		t.Fatal(err)
	}
	same(t, local, `{"tools": {"check": {"x": 1, "enabled": true}, "other": {"y": 2}}, "list": [9], "mine": true, `+
		`"new": {"a": {"b": 1}}}`)
}

func TestTheMergedValuesAreCopies(t *testing.T) {
	managed := load(t, `{"list": [1], "table": {"inner": [2]}}`)
	local := py.NewObject()
	if err := DeepMerge(local, managed, ""); err != nil {
		t.Fatal(err)
	}
	local.Set("list", append(local.Value("list").([]any), int64(3)))
	inner := local.Value("table").(*py.Object)
	inner.Set("inner", append(inner.Value("inner").([]any), int64(4)))
	same(t, managed, `{"list": [1], "table": {"inner": [2]}}`)
}

func TestAManagedObjectReplacesALocalNonObjectUnlessStrict(t *testing.T) {
	local := py.NewObject("permissions", secret)
	if err := DeepMerge(local, load(t, `{"permissions": {"allow": []}}`), ""); err != nil {
		t.Fatal(err)
	}
	same(t, local, `{"permissions": {"allow": []}}`)
	for _, current := range []string{`{"permissions": "` + secret + `"}`, `{"outer": {"permissions": "` + secret + `"}}`,
		`{"permissions": null}`} {
		managed := `{"permissions": {"allow": []}}`
		if strings.Contains(current, "outer") {
			managed = `{"outer": {"permissions": {}}}`
		}
		err := DeepMerge(load(t, current), load(t, managed), "Claude")
		if err == nil || err.Error() != "Claude managed setting permissions must be an object" {
			t.Errorf("%s: %v", current, err)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error names the value", current)
		}
	}
}

func TestStrictMergesAMissingObjectAsACopy(t *testing.T) {
	managed := load(t, `{"env": {"A": ""}}`)
	local := py.NewObject()
	if err := DeepMerge(local, managed, "Claude"); err != nil {
		t.Fatal(err)
	}
	same(t, local, `{"env": {"A": ""}}`)
	if local.Value("env") == managed.Value("env") {
		t.Error("the merged object is the managed one, not a copy")
	}
}

func TestMergedChangesNeitherArgument(t *testing.T) {
	base := load(t, `{"features": {"a": true}, "list": [1]}`)
	overlay := load(t, `{"features": {"b": false}, "list": [2]}`)
	result := Merged(base, overlay)
	same(t, result, `{"features": {"a": true, "b": false}, "list": [2]}`)
	result.Value("features").(*py.Object).Set("c", int64(1))
	result.Set("list", append(result.Value("list").([]any), int64(3)))
	same(t, base, `{"features": {"a": true}, "list": [1]}`)
	same(t, overlay, `{"features": {"b": false}, "list": [2]}`)
}

func TestUnionKeepsTheFirstOrderAndEachStringOnce(t *testing.T) {
	if got := UnionStrings([]string{"b", "a", "b"}, []string{"c", "a", "d"}); !slices.Equal(got, []string{"b", "a", "c", "d"}) {
		t.Errorf("got %v", got)
	}
	if got := UnionStrings(nil, []string{"x"}); !slices.Equal(got, []string{"x"}) {
		t.Errorf("got %v", got)
	}
}

func TestAStringArrayIsCheckedByLabelNeverByValue(t *testing.T) {
	if got, err := StringArray([]any{"a"}, "Pi skills"); err != nil || !slices.Equal(got, []string{"a"}) {
		t.Errorf("got %v %v", got, err)
	}
	for _, value := range []any{secret, []any{secret, int64(1)}, nil, py.NewObject("a", secret)} {
		_, err := StringArray(value, "Pi skills")
		if err == nil || err.Error() != "Pi skills must be a string array" {
			t.Errorf("%s: %v", py.Repr(value), err)
		}
	}
}

func TestLeavesReplaceTopLevelKeysWholeAndKeepTheRest(t *testing.T) {
	current := load(t, `{"guidance": {"description": "old", "local": 1}, "collapseKey": "c"}`)
	managed := load(t, `{"guidance": {"description": "new"}}`)
	result := MergeLeaves(current, managed)
	same(t, result, `{"guidance": {"description": "new"}, "collapseKey": "c"}`)
	result.Value("guidance").(*py.Object).Set("x", int64(1))
	same(t, managed, `{"guidance": {"description": "new"}}`)
	same(t, current.Value("guidance"), `{"description": "old", "local": 1}`)
}
