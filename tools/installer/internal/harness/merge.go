package harness

// The settings merger's shared primitives (harness/merge.py): the one deep merge, string-array union and top-level
// leaf merge every harness installer composes its settings with. Errors name a key or a label, never a value: a value
// may come from a machine-local secret setting.

import (
	"errors"
	"slices"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// DeepMerge merges managed into local in place: objects merge key by key at every depth (a managed a.b keeps a local
// a.c); any other managed value (an array, a scalar) replaces the local one whole, as a copy. A managed object
// meeting a local non-object replaces it, or, with strict (a label), is refused: "<strict> managed setting <key> must
// be an object".
func DeepMerge(local, managed *py.Object, strict string) error {
	for _, key := range managed.Keys() {
		value := managed.Value(key)
		mine, has := local.Get(key)
		valueObject, isObject := value.(*py.Object)
		mineObject, mineIsObject := mine.(*py.Object)
		switch {
		case isObject && mineIsObject:
			if err := DeepMerge(mineObject, valueObject, strict); err != nil {
				return err
			}
		case isObject && strict != "" && has:
			return errors.New(strict + " managed setting " + key + " must be an object")
		default:
			local.Set(key, py.DeepCopy(value))
		}
	}
	return nil
}

// Merged is a copy of base with overlay deep-merged over it; neither argument changes.
func Merged(base, overlay *py.Object) *py.Object {
	result := py.DeepCopy(base).(*py.Object)
	_ = DeepMerge(result, overlay, "")
	return result
}

// StringArray is value when it is an array of strings, else "<label> must be a string array".
func StringArray(value any, label string) ([]string, error) {
	if _, ok := value.([]any); !ok {
		if _, ok := value.([]string); !ok {
			return nil, errors.New(label + " must be a string array")
		}
	}
	items, ok := py.StringList(value)
	if !ok {
		return nil, errors.New(label + " must be a string array")
	}
	return items, nil
}

// UnionStrings is the strings of arrays in order, each once: the first array's order wins.
func UnionStrings(arrays ...[]string) []string {
	out := []string{}
	for _, array := range arrays {
		for _, item := range array {
			if !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
	}
	return out
}

// MergeLeaves is a copy of current whose top-level keys managed has are replaced whole by its values.
func MergeLeaves(current, managed *py.Object) *py.Object {
	return py.DeepCopy(current).(*py.Object).Update(py.DeepCopy(managed).(*py.Object))
}
