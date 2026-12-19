package py

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/BurntSushi/toml"
)

// TOMLError is tomllib.TOMLDecodeError. Its text is github.com/BurntSushi/toml's, not tomllib's (a deliberate
// difference: the message after "invalid TOML" names the same problem in other words).
type TOMLError struct{ Err error }

func (e *TOMLError) Error() string { return e.Err.Error() }

func (e *TOMLError) Unwrap() error { return e.Err }

// LoadsTOML is tomllib.loads(text): every table an *Object whose keys keep the document's order (a table's keys in
// the order they first appear, an implicitly created table where its first key names it), integers int64, floats
// float64, dates and times Datetime.
func LoadsTOML(text string) (*Object, error) {
	var data map[string]any
	meta, err := toml.Decode(text, &data)
	if err != nil {
		return nil, &TOMLError{err}
	}
	index := newOrder()
	index.walk(meta)
	return index.table(data, "").(*Object), nil
}

// order is the key order of every table instance, by instance path (names joined by \x00, an array-of-tables
// element as #N after its array).
type order struct {
	keys    map[string][]string
	inline  map[string][][]string // an inline array's flat key paths, relative to it, as the document lists them
	counted map[string]int        // the elements of each array of tables seen so far
}

func newOrder() *order {
	return &order{keys: map[string][]string{}, inline: map[string][][]string{}, counted: map[string]int{}}
}

func (o *order) note(instance, name string) {
	if !slices.Contains(o.keys[instance], name) {
		o.keys[instance] = append(o.keys[instance], name)
	}
}

func (o *order) walk(meta toml.MetaData) {
	for _, key := range meta.Keys() {
		instance := ""
		for depth, name := range key {
			o.note(instance, name)
			child := instance + "\x00" + name
			kind := meta.Type(key[:depth+1]...)
			last := depth == len(key)-1
			if kind == "ArrayHash" {
				if last {
					o.counted[child]++
					break
				}
				child += "#" + strconv.Itoa(o.counted[child]-1)
			} else if kind == "Array" && !last {
				o.inline[child] = append(o.inline[child], slices.Clone(key[depth+1:]))
				break
			}
			instance = child
		}
	}
}

// fromPaths is the order of the key paths of one inline table (relative paths, in the document's order).
func fromPaths(paths [][]string) *order {
	o := newOrder()
	for _, path := range paths {
		instance := ""
		for _, name := range path {
			o.note(instance, name)
			instance += "\x00" + name
		}
	}
	return o
}

// count is how many key paths the document lists for a table's contents (the table's own key not included).
func count(value any) int {
	total := 0
	switch v := value.(type) {
	case map[string]any:
		for _, item := range v {
			total += 1 + count(item)
		}
	case []any:
		for _, item := range v {
			if _, ok := item.(map[string]any); ok {
				total += count(item)
			}
		}
	}
	return total
}

func (o *order) table(data map[string]any, instance string) any {
	object := NewObject()
	names := slices.Clone(o.keys[instance])
	var rest []string
	for name := range data {
		if !slices.Contains(names, name) {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	for _, name := range append(names, rest...) {
		value, ok := data[name]
		if !ok {
			continue
		}
		object.Set(name, o.value(value, instance+"\x00"+name))
	}
	return object
}

func (o *order) value(value any, instance string) any {
	switch v := value.(type) {
	case map[string]any:
		return o.table(v, instance)
	case []map[string]any:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = o.table(item, instance+"#"+strconv.Itoa(index))
		}
		return out
	case []any:
		paths := o.inline[instance]
		out := make([]any, len(v))
		for index, item := range v {
			table, ok := item.(map[string]any)
			if !ok {
				out[index] = o.value(item, instance+"#"+strconv.Itoa(index))
				continue
			}
			size := min(count(table), len(paths))
			out[index] = fromPaths(paths[:size]).table(table, "")
			paths = paths[size:]
		}
		return out
	case time.Time:
		return datetime(v)
	}
	return value
}

func datetime(value time.Time) Datetime {
	// Python's isoformat: microseconds (six digits) only when not zero, an offset as +HH:MM.
	clock := value.Format("15:04:05")
	if micro := value.Nanosecond() / 1000; micro != 0 {
		clock += fmt.Sprintf(".%06d", micro)
	}
	switch value.Location().String() { // the TOML reader's local zones (its internal package's names)
	case "date-local":
		return Datetime{Text: value.Format("2006-01-02"), Kind: "date"}
	case "time-local":
		return Datetime{Text: clock, Kind: "time"}
	case "datetime-local":
		return Datetime{Text: value.Format("2006-01-02") + "T" + clock, Kind: "datetime"}
	}
	_, offset := value.Zone()
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	zone := fmt.Sprintf("%s%02d:%02d", sign, offset/3600, offset%3600/60)
	if offset%60 != 0 {
		zone += fmt.Sprintf(":%02d", offset%60)
	}
	return Datetime{Text: value.Format("2006-01-02") + "T" + clock + zone, Kind: "datetime"}
}
