// Package helper is loomgpu helper (formerly gpu-helper, #334): the Go side of the inline `python3 -I -c` snippets the
// GPU kits' launchers ran on Loomatic's machines (tools/gpu/lib/flow.sh, providers/vast/vast-llm,
// providers/colab/colab-llm and lib/proxy.sh) and of providers/colab/lib/hfsize.py. Each subcommand prints what its
// snippet printed and exits as it did.
//
//	loomgpu helper json EXPR             flow.sh's json(): one of the launchers' expressions over the JSON on stdin (d)
//	loomgpu helper at EPOCH              flow.sh's at(): the local time as HH:MM DD/MM
//	loomgpu helper session-known S FILE  colab-llm's and proxy.sh's record check: exit 0 when S is a key of FILE's
//	                                     object
//	loomgpu helper tunnel-models         colab-llm status: "[colab-llm] tunnel ok: ID ctx N" per model of /v1/models
//	                                     (stdin)
//	loomgpu helper vast-listed ID        vast-llm's listed(): yes or no from `vastai show instances --raw` (stdin),
//	                                     exit 2 when it is no list
//	loomgpu helper vast-labeled LABEL    vast-llm's create_failed(): the IDs of the instances labeled LABEL (stdin),
//	                                     exit 2 when it is no list
//	loomgpu helper hf-size REPO [GLOB...]  hfsize.py: the repo's download size in bytes (0 when unknown)
//
// json accepts exactly the expressions the launchers pass (a fixed table, not a Python evaluator): any other exits 2.
// An exception the snippet would have raised prints its traceback's last line and exits 1.
package helper

import (
	"fmt"
	"math"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

func loadStdin(deps kit.Deps) any {
	value, err := jsonvalue.Loads(kit.ReadStdin(deps.Stdin))
	if err != nil {
		py.Raise("JSONDecodeError", "%s", err)
	}
	return value
}

// first is d[0] for a list (IndexError when empty), a dict (KeyError 0) or another value (TypeError).
func first(d any) any {
	switch v := d.(type) {
	case []any:
		if len(v) == 0 {
			py.Raise("IndexError", "list index out of range")
		}
		return v[0]
	case py.Object:
		py.Raise("KeyError", "0")
	case string:
		if v == "" {
			py.Raise("IndexError", "string index out of range")
		}
		return py.Slice(v, 0, 1)
	}
	py.Raise("TypeError", "'%s' object is not subscriptable", py.TypeName(d))
	return nil
}

// floorDiv10 is value // 10.
func floorDiv10(value any) any {
	if py.IsIntOrBool(value) {
		number := py.IntBig(value)
		quotient, modulus := new(big.Int).DivMod(number, big.NewInt(10), new(big.Int))
		_ = modulus // Euclidean and floor division agree for a positive divisor
		return py.Number(quotient.String())
	}
	if !py.IsNumber(value) {
		py.Raise("TypeError", "unsupported operand type(s) for //: '%s' and 'int'", py.TypeName(value))
	}
	return math.Floor(py.Float(value) / 10)
}

// Expressions are the json() expressions the launchers use, each as the Python evaluated it over d.
var Expressions = map[string]func(d any) []any{
	`print(d.get("publicIpAddress") or "")`: func(d any) []any { return []any{py.Or(py.Get(d, "publicIpAddress"), "")} },
	`print((d.get("identity") or {}).get("systemAssignedIdentity") or "")`: func(d any) []any {
		return []any{py.Or(py.Get(py.Or(py.Get(d, "identity"), py.NewObject()), "systemAssignedIdentity"), "")}
	},
	`print(d.get("actual_status") or "pending")`: func(d any) []any { return []any{py.Or(py.Get(d, "actual_status"), "pending")} },
	`print(d.get("actual_status") or "gone")`:    func(d any) []any { return []any{py.Or(py.Get(d, "actual_status"), "gone")} },
	`print(d[0]["dph_total"] if d else "")`: func(d any) []any {
		if !py.Truthy(d) {
			return []any{""}
		}
		return []any{py.Item(first(d), "dph_total")}
	},
	`print(d[0].get("inet_down") or 0 if d else 0)`: func(d any) []any {
		if !py.Truthy(d) {
			return []any{0}
		}
		return []any{py.Or(py.Get(first(d), "inet_down"), 0)}
	},
	`print(d[0]["id"])`: func(d any) []any { return []any{py.Item(first(d), "id")} },
	`print(d[0].get("cpu_cores_effective") or 0)`: func(d any) []any {
		return []any{py.Or(py.Get(first(d), "cpu_cores_effective"), 0)}
	},
	`print((d[0].get("compute_cap") or 0) // 10)`: func(d any) []any {
		return []any{floorDiv10(py.Or(py.Get(first(d), "compute_cap"), 0))}
	},
	`print(d[0].get("inet_down_cost") or 0)`: func(d any) []any { return []any{py.Or(py.Get(first(d), "inet_down_cost"), 0)} },
	`print(d.get("new_contract") or "") if d.get("success") else print("")`: func(d any) []any {
		if py.Truthy(py.Get(d, "success")) {
			return []any{py.Or(py.Get(d, "new_contract"), "")}
		}
		return []any{""}
	},
	`print(d.get("actual_status") or "?", d.get("dph_total") or "?")`: func(d any) []any {
		return []any{py.Or(py.Get(d, "actual_status"), "?"), py.Or(py.Get(d, "dph_total"), "?")}
	},
}

func emit(deps kit.Deps, values ...any) {
	texts := make([]string, len(values))
	for index, value := range values {
		texts[index] = py.Str(value)
	}
	fmt.Fprintln(deps.Stdout, strings.Join(texts, " "))
}

// Main runs loomgpu helper (formerly gpu-helper) with argv (without the program name): its exit code.
func Main(argv []string, deps kit.Deps) int {
	deps = deps.Fill()
	if len(argv) == 0 {
		fmt.Fprintln(deps.Stderr, "usage: loomgpu helper json EXPR | at EPOCH | session-known SESSION FILE | tunnel-models | "+
			"vast-listed ID | vast-labeled LABEL | hf-size REPO [GLOB...]")
		return 2
	}
	command, args := argv[0], argv[1:]
	if command == "json" {
		if len(args) != 1 || Expressions[args[0]] == nil {
			fmt.Fprintf(deps.Stderr, "loomgpu helper: unsupported json expression: %s\n", strings.Join(args, " "))
			return 2
		}
	}
	return kit.Run(deps.Stderr, nil, func() int { return run(command, args, deps) })
}

func run(command string, args []string, deps kit.Deps) int {
	switch command {
	case "json":
		d := loadStdin(deps)
		emit(deps, Expressions[args[0]](d)...)
	case "at":
		epoch := py.Int(kit.Arg(args, 0))
		fmt.Fprintln(deps.Stdout, time.Unix(epoch, 0).Local().Format("15:04 02/01"))
	case "session-known":
		// sys.exit(0 if sys.argv[1] in json.load(open(sys.argv[2])) else 1): an unreadable file is the snippet's
		// traceback (exit 1, its stderr silenced by the callers).
		session, file := kit.Arg(args, 0), kit.Arg(args, 1)
		data, err := os.ReadFile(file)
		if err != nil {
			py.Raise("FileNotFoundError", "%s", err)
		}
		value, err := jsonvalue.Loads(string(data))
		if err != nil {
			py.Raise("JSONDecodeError", "%s", err)
		}
		if !py.Contains(value, session) {
			return 1
		}
	case "tunnel-models":
		for _, model := range py.List(py.Item(loadStdin(deps), "data")) {
			emit(deps, "[colab-llm] tunnel ok:", py.Item(model, "id"), "ctx", py.Get(model, "max_model_len"))
		}
	case "vast-listed":
		id := kit.Arg(args, 0)
		d := loadStdin(deps)
		list, ok := d.([]any)
		if !ok {
			return 2
		}
		answer := "no"
		for _, row := range list {
			if py.IsDict(row) && py.Str(py.Get(row, "id")) == id {
				answer = "yes"
				break
			}
		}
		fmt.Fprintln(deps.Stdout, answer)
	case "vast-labeled":
		label := kit.Arg(args, 0)
		d := loadStdin(deps)
		list, ok := d.([]any)
		if !ok {
			return 2
		}
		var ids []string
		for _, row := range list {
			if py.IsDict(row) && py.Eq(py.Get(row, "label"), label) {
				ids = append(ids, py.Str(py.Get(row, "id")))
			}
		}
		fmt.Fprintln(deps.Stdout, strings.Join(ids, " "))
	case "hf-size":
		fmt.Fprintln(deps.Stdout, HFSize(deps, HFBase, kit.Arg(args, 0), args[1:]))
	default:
		fmt.Fprintf(deps.Stderr, "loomgpu helper: unknown command %s\n", command)
		return 2
	}
	return 0
}

// HFBase is the Hugging Face Hub (a test points it at a fake).
var HFBase = "https://huggingface.co"

// HFSize is the total download size of a repo's files (only those matching globs, when given) from the public
// API; any failure is 0.
func HFSize(deps kit.Deps, base, repo string, globs []string) (total string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(*py.Exception); !ok {
				panic(recovered)
			}
			total = "0"
		}
	}()
	data := kit.URLOpen(deps.Client, base+"/api/models/"+repo+"?blobs=true", 20*time.Second)
	value, err := jsonvalue.Loads(string(data))
	if err != nil {
		return "0"
	}
	var sum any = 0
	for _, sibling := range py.List(py.GetOr(value, "siblings", []any{})) {
		keep := len(globs) == 0
		for _, glob := range globs {
			if py.FNMatch(py.Str(py.Item(sibling, "rfilename")), glob) {
				keep = true
			}
		}
		if keep {
			sum = py.Add(sum, py.Or(py.Get(sibling, "size"), 0))
		}
	}
	switch v := sum.(type) {
	case *big.Int:
		return v.String()
	case float64:
		return py.FloatStr(v)
	}
	return strconv.Itoa(sum.(int))
}
