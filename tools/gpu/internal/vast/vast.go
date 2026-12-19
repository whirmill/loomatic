// Package vast is loomgpu profiles vast (formerly vast-profiles, #334), the port of
// tools/gpu/providers/vast/lib/vast_profiles.py: the serving profiles plus Vast's offer search, ranking and pick, and
// the vast provider's additive Pi sync.
//
//	loomgpu profiles vast list | env [PROFILE] | manifest PROFILE | pi-sync
//	loomgpu profiles vast search-query PROFILE [MIN_INET_DOWN]
//	loomgpu profiles vast offer-table [PROFILE HOURS LIMIT [SAVE [cost|time]]]   (rows on stdin)
//	loomgpu profiles vast pick-offer PROFILE OFFER_ID SAVED   (rows on stdin: the row to rent, as a JSON list)
//	loomgpu profiles vast hf-files REPO REVISION [GLOB...]   (maintainers: file list with sizes and SHA-256)
//
// Never reads Vast or Pi credentials. Exit 1 with the message on a ValueError, OSError or KeyError, as the Python.
package vast

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/serving"
)

// KitName is the kit's component and directory name.
const KitName = "vast-llm"

// Paths are where the kit's data is: its directory (profiles.json) and the generic layer's (the catalog).
type Paths struct {
	Kit     string
	Generic string
}

// KitPaths resolves the kit as the Python module did: the installed ~/.local/share/vast-llm (lib/serving.py beside
// it), or a checkout's provider directory whose generic layer is tools/gpu.
func KitPaths(kitDir string) Paths {
	return Paths{Kit: kitDir, Generic: GenericDir(kitDir)}
}

// GenericDir is the generic layer's root for a kit directory: the kit itself when installed (its catalog.json, or
// the Python's lib/serving.py, beside it), else the checkout's tools/gpu two levels up.
func GenericDir(kitDir string) string {
	if common.Exists(filepath.Join(kitDir, "catalog.json")) || common.Exists(filepath.Join(kitDir, "lib/serving.py")) {
		return kitDir
	}
	if checkout := filepath.Dir(filepath.Dir(kitDir)); common.Exists(filepath.Join(checkout, "catalog/catalog.json")) {
		return checkout
	}
	return kitDir
}

// Load is vast-llm's profiles (VAST_LLM_PROFILES, else the kit's profiles.json) with the shared catalog, validated.
func Load(environ map[string]string, paths Paths) py.Object {
	profiles := environ["VAST_LLM_PROFILES"]
	if profiles == "" {
		profiles = filepath.Join(paths.Kit, "profiles.json")
	}
	return serving.Load(profiles, common.CatalogPath(environ, paths.Generic))
}

// PiModels is the vast provider the installer merges into Pi: the repository's profiles, validated.
func PiModels(repo, port string) py.Object {
	doc := serving.Load(filepath.Join(repo, "tools/gpu/providers/vast/profiles.json"),
		filepath.Join(repo, "tools/gpu/catalog/catalog.json"))
	return serving.Provider(doc, port, "Vast")
}

var inetDown = py.Pattern(`inet_down\s*>=\s*([0-9]+(?:\.[0-9]+)?)`)

// SearchQuery is the profile's offer query for offers, its inet_down raised to the bandwidth floor: floor (Mb/s, 0 =
// none; nil = the profile's optional min_inet_down).
func SearchQuery(doc py.Object, name string, floor any) string {
	profile := py.Item(py.Item(doc, "profiles"), name)
	query := py.Item(profile, "offer")
	if floor == nil {
		floor = py.GetOr(profile, "min_inet_down", 0)
	}
	if !py.Less(0, floor) {
		return py.Str(query)
	}
	text := py.Str(query)
	current := inetDown.FindStringSubmatchIndex(text)
	if current != nil && py.ParseFloat(text[current[2]:current[3]]) >= py.Float(floor) {
		return text
	}
	term := "inet_down>=" + py.Format(floor, "g")
	if current != nil {
		return text[:current[0]] + term + text[current[1]:]
	}
	return text + " " + term
}

// DownloadCost is the USD the host bills to download the profile's model once (inet_down_cost per GB).
func DownloadCost(doc py.Object, name string, row any) float64 {
	gb := serving.ModelBytesFloat(doc, py.Item(py.Item(py.Item(doc, "profiles"), name), "model")) / 1e9
	return gb * py.Float(py.Or(py.Get(row, "inet_down_cost"), 0))
}

// ContainerRAMGB is the container's share of host RAM: cpu_ram (MB) times the rented share gpu_frac.
func ContainerRAMGB(row any) float64 {
	return py.Float(py.Or(py.Get(row, "cpu_ram"), 0)) / 1024 * py.Float(py.Or(py.Get(row, "gpu_frac"), 1))
}

// MinContainerRAM is the profile's min_container_ram_gb (0 = none).
func MinContainerRAM(doc py.Object, name string) any {
	var source any = py.NewObject()
	if doc != nil && doc.Len() > 0 {
		source = doc
	}
	profile := py.GetOr(py.GetOr(source, "profiles", py.NewObject()), name, py.NewObject())
	return py.Or(py.Get(profile, "min_container_ram_gb"), 0)
}

// RAMOk reports an offer giving the container at least minimum GB (no minimum: always).
func RAMOk(row any, minimum any) bool {
	return !py.Truthy(minimum) || ContainerRAMGB(row) >= py.Float(minimum)
}

// OfferTable formats `vastai search offers --raw` rows; with a profile (doc and name), READY is the estimated minutes
// until the model answers and the rows are ranked by the cost of that setup plus hours of use (by cost) or by READY
// (by time), each breaking the other's ties.
func OfferTable(rows any, doc py.Object, name string, hours float64, limit int64, by string) string {
	list, ok := rows.([]any)
	if !ok {
		common.ValueError("Unexpected vastai search output")
	}
	if by != "cost" && by != "time" {
		common.ValueError("Rank offers by cost or time")
	}
	estimated := doc != nil && py.Contains(py.GetOr(doc, "profiles", py.NewObject()), name)
	var minimum any = 0
	if estimated {
		minimum = MinContainerRAM(doc, name)
	}
	moe := estimated && serving.HostRAMMoE(doc, name)
	ramColumn := estimated && (moe || py.Less(0, minimum))
	hidden := 0
	var kept []any
	for _, row := range list {
		if !RAMOk(row, minimum) {
			hidden++
		} else {
			kept = append(kept, row)
		}
	}
	type ranked struct {
		row                    any
		setup, download, total float64
	}
	items := make([]ranked, len(kept))
	for index, row := range kept {
		items[index].row = row
		if estimated {
			setup := serving.SetupMinutes(doc, name, py.Float(py.Or(py.Get(row, "inet_down"), 0)),
				py.Float(py.Or(py.Get(row, "cpu_cores_effective"), 0)))
			download := DownloadCost(doc, name, row)
			object := py.AsObject(row)
			object.Set("_setup", setup)
			object.Set("_download", download)
			total := py.Float(py.Or(py.Get(row, "dph_total"), 0))*(setup/60+hours) + download
			object.Set("_cost", total)
			items[index].setup, items[index].download, items[index].total = setup, download, total
		}
	}
	if estimated {
		sort.SliceStable(items, func(i, j int) bool {
			a, b := items[i], items[j]
			if by == "time" {
				return a.setup < b.setup || a.setup == b.setup && a.total < b.total
			}
			return a.total < b.total || a.total == b.total && a.setup < b.setup
		})
	}
	if limit != 0 {
		n := int64(len(items))
		end := limit
		if end < 0 {
			end += n
		}
		end = max(0, min(end, n))
		items = items[:end]
	}
	head := py.Format("OFFER", ">10")
	if estimated {
		head += " " + py.Format("READY", ">6") + " " + py.Format("$ +"+py.G(hours)+"h", ">8") + " " +
			py.Format("$ DL", ">5")
	}
	head += " " + py.Format("GPUS", ">4") + " " + py.Format("GPU", "14") + " " + py.Format("GB/GPU", ">6") + " " +
		py.Format("$/h", ">7") + " " + py.Format("NET Mb/s", ">8") + " " + py.Format("REL", ">5") + " " +
		py.Format("CUDA", ">5") + " " + py.Format("CPU", ">4")
	if moe {
		head += " " + py.Format("PCIe GB/s", ">9")
	}
	if ramColumn {
		head += " " + py.Format("RAM GB", ">6")
	}
	lines := []string{head + "  WHERE"}
	for _, item := range items {
		row := item.row
		line := py.Format(py.GetOr(row, "id", "?"), ">10")
		if estimated {
			line += " " + py.Format(item.setup, ">4.0f") + "m " + py.Format(item.total, ">8.2f") + " " +
				py.Format(item.download, ">5.2f")
		}
		gpuName := py.Slice(py.Str(py.GetOr(row, "gpu_name", "?")), 0, 14)
		line += " " + py.Format(py.GetOr(row, "num_gpus", "?"), ">4") + " " + py.Format(gpuName, "14") + " " +
			py.Format(py.Float(py.Or(py.Get(row, "gpu_ram"), 0))/1024, ">6.0f") + " " +
			py.Format(py.Or(py.Get(row, "dph_total"), 0), ">7.3f") + " " +
			py.Format(py.Or(py.Get(row, "inet_down"), 0), ">8.0f") + " " +
			py.Format(py.Or(py.Get(row, "reliability"), 0), ">5.3f") + " " +
			py.Format(py.Or(py.Get(row, "cuda_max_good"), 0), ">5") + " " +
			py.Format(py.Or(py.Get(row, "cpu_cores_effective"), 0), ">4.0f")
		if moe {
			line += " " + py.Format(py.Or(py.Get(row, "pcie_bw"), 0), ">9.1f")
		}
		if ramColumn {
			line += " " + py.Format(ContainerRAMGB(row), ">6.0f")
		}
		lines = append(lines, line+"  "+py.Str(py.Or(py.Get(row, "geolocation"), "?")))
	}
	if hidden > 0 {
		lines = append(lines, fmt.Sprintf("(%d offers hidden: the container's RAM share, cpu_ram x gpu_frac, is "+
			"under the profile's %s GB)", hidden, py.Str(minimum)))
	}
	return strings.Join(lines, "\n")
}

// RememberOffers is what up needs to recognise an offer Vast re-listed under another ID: machine and price.
func RememberOffers(rows any, name string) py.Object {
	offers := py.NewObject()
	for _, row := range py.List(rows) {
		if py.Get(row, "id") != nil {
			offers.Set(py.Str(py.Item(row, "id")), py.NewObject("machine_id", py.Get(row, "machine_id"),
				"dph_total", py.Get(row, "dph_total")))
		}
	}
	return py.NewObject("profile", name, "offers", offers)
}

// PickOffer is the row to rent: offerID itself or, when it is no longer listed, the cheapest offer on the same
// machine at no more than the price offers showed. Offers whose container RAM share is under minRAM are never
// picked. It returns the row (nil: none) and a note.
func PickOffer(rows any, offerID int64, name string, saved any, minRAM any) (any, string) {
	list, ok := rows.([]any)
	if !ok {
		common.ValueError("Unexpected vastai search output")
	}
	for _, row := range list {
		if py.Eq(py.Get(row, "id"), offerID) && !RAMOk(row, minRAM) {
			return nil, fmt.Sprintf("offer %d gives the container about %s GB of RAM (cpu_ram x gpu_frac), under "+
				"the %s GB profile %s needs", offerID, py.Format(ContainerRAMGB(row), ".0f"), py.Format(minRAM, "g"), name)
		}
	}
	var kept []any
	for _, row := range list {
		if RAMOk(row, minRAM) {
			kept = append(kept, row)
		}
	}
	for _, row := range kept {
		if py.Eq(py.Get(row, "id"), offerID) {
			return row, ""
		}
	}
	var savedObject any = py.NewObject()
	if py.Truthy(saved) {
		savedObject = saved
	}
	var seen any
	if py.Eq(py.Get(savedObject, "profile"), name) {
		seen = py.Get(py.GetOr(savedObject, "offers", py.NewObject()), strconv.FormatInt(offerID, 10))
	}
	if !py.Truthy(seen) || py.Get(seen, "machine_id") == nil || py.Get(seen, "dph_total") == nil {
		return nil, ""
	}
	var best any
	for _, row := range kept {
		dph := py.Get(row, "dph_total")
		if py.Eq(py.Get(row, "machine_id"), py.Item(seen, "machine_id")) && dph != nil &&
			py.Float(dph) <= py.Float(py.Item(seen, "dph_total"))+1e-9 {
			if best == nil || py.Less(dph, py.Item(best, "dph_total")) {
				best = row
			}
		}
	}
	if best == nil {
		return nil, ""
	}
	return best, fmt.Sprintf("offer %d is now listed as offer %s on the same machine %s: $%s/h (was $%s/h)", offerID,
		py.Str(py.Item(best, "id")), py.Str(py.Item(seen, "machine_id")), py.Format(py.Item(best, "dph_total"), ".3f"),
		py.Format(py.Item(seen, "dph_total"), ".3f"))
}

// PiSync merges the vast provider into Pi's models.json (additive, locked, atomic) and says so.
func PiSync(deps kit.Deps, doc py.Object) {
	environ := deps.Env()
	agent := deps.AgentDir()
	target := filepath.Join(agent, "models.json")
	release := common.ConfigurationLock(environ, []string{agent})
	defer release()
	before := common.Fingerprint(target)
	current := common.ReadObject(target)
	port, ok := environ["VAST_LLM_PORT"]
	if !ok {
		port = "18081"
	}
	merged := common.MergeModels(current, serving.Provider(doc, port, "Vast"), "vast")
	if !py.Eq(current, merged) {
		common.WritePrivate(target, common.DumpsIndent(merged), 0o600, before)
	}
	release()
	fmt.Fprintln(deps.Stdout, "Pi vast provider synchronized (existing values preserved)")
}

// Main runs loomgpu profiles vast (formerly vast-profiles) with argv (without the program name): its exit code.
func Main(argv []string, deps kit.Deps) int {
	deps = deps.Fill()
	return kit.Run(deps.Stderr, []string{"ValueError", "OSError", "KeyError"}, func() int {
		run(argv, deps)
		return 0
	})
}

func loadStdin(stdin io.Reader) any {
	value, err := jsonvalue.Loads(kit.ReadStdin(stdin))
	if err != nil {
		py.Raise("JSONDecodeError", "%s", err)
	}
	return value
}

func run(argv []string, deps kit.Deps) {
	environ := deps.Env()
	kitDir := deps.Kit
	if kitDir == "" {
		kitDir = filepath.Join(deps.Home(), ".local/share", KitName)
	}
	paths := KitPaths(kitDir)
	out := deps.Stdout
	command := ""
	if len(argv) > 0 {
		command = argv[0]
	}
	switch command {
	case "hf-files":
		for _, item := range serving.HFFiles(deps.Client, kit.Arg(argv, 1), kit.Arg(argv, 2), argv[min(3, len(argv)):]) {
			fmt.Fprintln(out, common.Dumps(item))
		}
		return
	case "offer-table": // offer-table [PROFILE HOURS LIMIT [SAVE [cost|time]]]
		rows := loadStdin(deps.Stdin)
		if len(argv) > 1 {
			by := "cost"
			if len(argv) > 5 {
				by = argv[5]
			}
			doc := Load(environ, paths)
			name := kit.Arg(argv, 1)
			hours := py.ParseFloat(kit.Arg(argv, 2))
			limit := py.Int(kit.Arg(argv, 3))
			fmt.Fprintln(out, OfferTable(rows, doc, name, hours, limit, by))
			if len(argv) > 4 {
				if err := os.WriteFile(argv[4], []byte(common.Dumps(RememberOffers(rows, argv[1]))), 0o666); err != nil {
					common.OSError(err)
				}
			}
		} else {
			fmt.Fprintln(out, OfferTable(rows, nil, "", 0, 0, "cost"))
		}
		return
	case "pick-offer": // pick-offer PROFILE OFFER_ID SAVED
		var saved any
		if data, err := os.ReadFile(kit.Arg(argv, 3)); err == nil && utf8.Valid(data) {
			if value, err := jsonvalue.Loads(string(data)); err == nil {
				saved = value
			}
		}
		rows := loadStdin(deps.Stdin)
		offerID := py.Int(kit.Arg(argv, 2))
		name := kit.Arg(argv, 1)
		row, note := PickOffer(rows, offerID, name, saved, MinContainerRAM(Load(environ, paths), name))
		if note != "" {
			fmt.Fprintf(deps.Stderr, "[vast-llm] %s\n", note)
		}
		result := []any{}
		if py.Truthy(row) {
			result = append(result, row)
		}
		fmt.Fprintln(out, common.Dumps(result))
		return
	}
	doc := Load(environ, paths)
	switch command {
	case "list":
		profiles := py.Item(doc, "profiles").(py.Object)
		for _, name := range profiles.Keys() {
			p, _ := profiles.Get(name)
			mark := " "
			if py.Eq(py.Get(doc, "default"), name) {
				mark = "*"
			}
			fmt.Fprintf(out, "%s %s %s x %s  %s %s\n", mark, py.Format(name, "18"), py.Str(py.Item(p, "slots")),
				py.Format(py.Item(p, "ctx_per_slot"), ">7"), py.Format(py.Item(p, "model"), "20"),
				py.Str(py.GetOr(p, "description", "")))
		}
	case "env":
		name := py.Str(py.Item(doc, "default"))
		if len(argv) > 1 {
			name = argv[1]
		}
		for _, pair := range serving.ProfileEnv(doc, name, environ) {
			fmt.Fprintf(out, "%s=%s\n", pair.Key, py.Quote(pair.Value))
		}
	case "search-query": // search-query PROFILE [MIN_INET_DOWN]
		name := kit.Arg(argv, 1)
		if !py.Contains(py.Item(doc, "profiles"), name) {
			common.ValueError("Unknown vast-llm profile %s", name)
		}
		var floor any
		if len(argv) > 2 && argv[2] != "" {
			floor = py.ParseFloat(argv[2])
		}
		fmt.Fprintln(out, SearchQuery(doc, name, floor))
	case "manifest":
		fmt.Fprintln(out, common.DumpsWith(serving.Manifest(doc, kit.Arg(argv, 1)), indent2))
	case "setup-minutes": // setup-minutes PROFILE INET_DOWN_MBPS [CPU_CORES]
		name := kit.Arg(argv, 1)
		inet := py.ParseFloat(kit.Arg(argv, 2))
		cores := 0.0
		if len(argv) > 3 {
			cores = py.ParseFloat(argv[3])
		}
		fmt.Fprintln(out, py.RoundInt(serving.SetupMinutes(doc, name, inet, cores)))
	case "pi-sync":
		PiSync(deps, doc)
	default:
		common.ValueError("Expected list, env, manifest, search-query, offer-table, pick-offer, pi-sync, hf-files or " +
			"setup-minutes")
	}
}

var indent2 = jsonout.Options{Indent: 2}
