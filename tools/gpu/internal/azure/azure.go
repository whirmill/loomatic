// Package azure is loomgpu profiles azure (formerly azure-profiles, #334), the port of
// tools/gpu/providers/azure/lib/azure_profiles.py: the Azure profiles (each names a validated vast-llm serving profile
// and the VM sizes that run it), the pinned subscription, the public Retail Prices, cloud-init and the additive Pi
// provider. Nothing here calls Azure with credentials: the az outputs the launcher fetches arrive on stdin.
//
//	loomgpu profiles azure list | env PROFILE [SIZE] | manifest PROFILE | pi-sync | rg-name PROFILE | config
//	loomgpu profiles azure check-account
//	loomgpu profiles azure offers [PROFILE] [HOURS] [REGION] | price PROFILE SIZE spot|regular [REGION] | setup-minutes
//	loomgpu profiles azure cloud-init | sku-check SIZE REGION | quota-check SIZE spot|regular | leftovers GROUP
//	loomgpu profiles azure vm-state
//	loomgpu profiles azure guard-time EPOCH
//
// Exit 1 with the message on a ValueError, OSError, KeyError or IndexError; leftovers exits 3 when something is left.
package azure

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/serving"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

// KitName is the kit's component and directory name.
const KitName = "azure-llm"

// DefaultPricesURL is the public Retail Prices API (AZURE_LLM_PRICES_URL overrides it).
const DefaultPricesURL = "https://prices.azure.com/api/retail/prices"

var (
	name   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	size   = regexp.MustCompile(`^Standard_[A-Za-z0-9_]+$`)
	region = regexp.MustCompile(`^[a-z][a-z0-9]+$`)
	// A pinned image: publisher:offer:sku:version, never "latest".
	image = regexp.MustCompile(`^[a-z0-9-]+:[a-z0-9._-]+:[a-z0-9._-]+:[0-9][0-9.]*$`)
	user  = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	guid  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	gpus  = py.Pattern(`num_gpus\s*=\s*([0-9]+)`)
)

// MaxHours caps the deadline: the auto-shutdown backstop is a daily UTC time 10 min after it, so a deadline at most
// this far from now keeps its first firing after the deadline.
const MaxHours = 23

// BackstopDelay is the backstop's delay after the deadline, in seconds.
const BackstopDelay = 600

// DiskTiers are the Premium SSD tiers (GiB, name): the OS disk bills at the smallest that holds it.
var DiskTiers = []struct {
	GB   int64
	Name string
}{{4, "P1"}, {8, "P2"}, {16, "P3"}, {32, "P4"}, {64, "P6"}, {128, "P10"}, {256, "P15"}, {512, "P20"},
	{1024, "P30"}, {2048, "P40"}}

const hoursPerMonth = 730

// bootExtraMinutes: VM provisioning and cloud-init before the shared setup starts.
const bootExtraMinutes = 5.0

// Production reports a production subscription name ("Production", "prod", "Prod-EU"), case-insensitively: the
// Python's production|(?<![a-z0-9])prod(?![a-z0-9]).
func Production(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "production") {
		return true
	}
	alnum := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' }
	for index := 0; ; {
		found := strings.Index(lower[index:], "prod")
		if found < 0 {
			return false
		}
		at := index + found
		end := at + 4
		if (at == 0 || !alnum(lower[at-1])) && (end >= len(lower) || !alnum(lower[end])) {
			return true
		}
		index = at + 1
	}
}

func valueError(format string, args ...any) { common.ValueError(format, args...) }

func positiveInt(value any) bool { return py.IsInt(value) && py.Less(0, value) }

// Paths locate the kit's data: its profiles, the serving profiles they name and the generic layer.
type Paths struct {
	Profiles, VastProfiles, Generic string
}

// KitPaths resolves the kit as the Python module did (AZURE_LLM_PROFILES, the kit's vast-profiles.json or a
// checkout's providers/vast/profiles.json).
func KitPaths(environ map[string]string, kitDir string) Paths {
	profiles := environ["AZURE_LLM_PROFILES"]
	if profiles == "" {
		profiles = filepath.Join(kitDir, "profiles.json")
	}
	vastProfiles := filepath.Join(kitDir, "vast-profiles.json")
	if !common.Exists(vastProfiles) {
		vastProfiles = filepath.Join(filepath.Dir(kitDir), "vast/profiles.json")
	}
	return Paths{Profiles: profiles, VastProfiles: vastProfiles, Generic: vast.GenericDir(kitDir)}
}

// Load reads the Azure profiles, each validated against the vast-llm profile it runs and the VM sizes it may rent.
func Load(path, vastPath, catalog string) py.Object {
	doc := common.ReadObject(path)
	vastDoc := serving.Load(vastPath, catalog)
	if text, ok := py.Get(doc, "region").(string); !ok || !region.MatchString(text) {
		valueError("azure-llm profiles: invalid region")
	}
	if text, ok := py.Get(doc, "image").(string); !ok || !image.MatchString(text) {
		valueError("azure-llm profiles: image must be a pinned publisher:offer:sku:version URN")
	}
	if text, ok := py.Get(doc, "admin_user").(string); !ok || !user.MatchString(text) || text == "root" {
		valueError("azure-llm profiles: invalid admin_user")
	}
	if !positiveInt(py.Get(doc, "download_mbps")) {
		valueError("azure-llm profiles: download_mbps must be a positive whole Mb/s")
	}
	sizes, ok := py.Get(doc, "vm_sizes").(py.Object)
	if !ok || sizes.Len() == 0 {
		valueError("azure-llm profiles: missing vm_sizes")
	}
	for _, sizeName := range sizes.Keys() {
		spec, _ := sizes.Get(sizeName)
		if !size.MatchString(sizeName) || !py.IsDict(spec) {
			valueError("azure-llm vm size %s: invalid name", sizeName)
		}
		for _, key := range []string{"gpus", "vcpus", "memory_gb"} {
			if !positiveInt(py.Get(spec, key)) {
				valueError("azure-llm vm size %s: invalid %s", sizeName, key)
			}
		}
		arch := py.Str(py.GetOr(spec, "cuda_arch", ""))
		if !serving.Archs.MatchString(arch) || strings.Contains(py.Str(py.Get(spec, "cuda_arch")), ";") {
			valueError("azure-llm vm size %s: cuda_arch must be the GPU's one arch", sizeName)
		}
		if py.Has(spec, "zones") {
			valueError("azure-llm vm size %s: zones are read from az vm list-skus, not pinned", sizeName)
		}
		family, familyOK := py.Get(spec, "quota_family").(string)
		if !py.IsStr(py.Get(spec, "gpu")) || !familyOK || !name.MatchString(family) {
			valueError("azure-llm vm size %s: needs gpu and quota_family", sizeName)
		}
	}
	profiles, ok := py.Get(doc, "profiles").(py.Object)
	if !ok || profiles.Len() == 0 || !py.Contains(profiles, py.Get(doc, "default")) {
		valueError("azure-llm profiles: missing profiles or invalid default")
	}
	vastProfiles := py.Item(vastDoc, "profiles").(py.Object)
	for _, profileName := range profiles.Keys() {
		profile, _ := profiles.Get(profileName)
		if !name.MatchString(profileName) || !py.IsDict(profile) {
			valueError("azure-llm profile %s: invalid name", profileName)
		}
		var base any
		if key, ok := py.Get(profile, "vast_profile").(string); ok {
			base, _ = vastProfiles.Get(key)
		}
		if base == nil {
			valueError("azure-llm profile %s: unknown vast_profile", profileName)
		}
		kind := py.Item(py.Item(py.Item(vastDoc, "runtimes"), py.Str(py.Item(base, "runtime"))), "kind")
		wanted, ok := py.Get(profile, "vm_sizes").([]any)
		valid := ok && len(wanted) > 0
		seen := map[string]bool{}
		for _, item := range wanted {
			text, isText := item.(string)
			if !isText || !sizes.Has(text) || seen[text] {
				valid = false
			}
			seen[text] = true
		}
		if !valid {
			valueError("azure-llm profile %s: vm_sizes must list known sizes once", profileName)
		}
		match := gpus.FindStringSubmatch(py.Str(py.Item(base, "offer")))
		for _, item := range wanted {
			sizeName := item.(string)
			spec := py.Item(sizes, sizeName)
			if match != nil && !py.Eq(py.Item(spec, "gpus"), py.Int(match[1])) {
				valueError("azure-llm profile %s: %s has %s GPUs, the profile needs %s", profileName, sizeName,
					py.Str(py.Item(spec, "gpus")), match[1])
			}
			if py.Eq(kind, "llama.cpp") && !slices.Contains(strings.Split(py.Str(py.Item(base, "cuda_arch")), ";"),
				py.Str(py.Item(spec, "cuda_arch"))) {
				valueError("azure-llm profile %s: %s (sm_%s) is not among the profile's cuda_arch", profileName,
					sizeName, py.Str(py.Item(spec, "cuda_arch")))
			}
			if py.Less(py.Item(spec, "memory_gb"), py.Or(py.Get(base, "min_container_ram_gb"), 0)) {
				valueError("azure-llm profile %s: %s has %s GB RAM, under the profile's min_container_ram_gb %s",
					profileName, sizeName, py.Str(py.Item(spec, "memory_gb")), py.Str(py.Item(base, "min_container_ram_gb")))
			}
		}
		if !py.IsStr(py.GetOr(profile, "description", "")) {
			valueError("azure-llm profile %s: invalid description", profileName)
		}
	}
	doc.Set("vast", vastDoc)
	return doc
}

// Derived is a vast-llm document whose profiles are the Azure ones (each its vast profile's content).
func Derived(doc py.Object) py.Object {
	vastDoc := py.Item(doc, "vast").(py.Object)
	result := vastDoc.Copy()
	result.Set("default", py.Item(doc, "default"))
	profiles := py.NewObject()
	azureProfiles := py.Item(doc, "profiles").(py.Object)
	for _, profileName := range azureProfiles.Keys() {
		p, _ := azureProfiles.Get(profileName)
		profiles.Set(profileName, py.Item(py.Item(vastDoc, "profiles"), py.Str(py.Item(p, "vast_profile"))))
	}
	result.Set("profiles", profiles)
	return result
}

// PickSize is the profile's size: the one given (it must be one of the profile's), else its first.
func PickSize(doc py.Object, profileName, sizeName string) string {
	profiles := py.Item(doc, "profiles").(py.Object)
	if !profiles.Has(profileName) {
		valueError("Unknown azure-llm profile %s", profileName)
	}
	var sizes []string
	for _, item := range py.List(py.Item(py.Item(profiles, profileName), "vm_sizes")) {
		sizes = append(sizes, py.Str(item))
	}
	if sizeName != "" && !slices.Contains(sizes, sizeName) {
		valueError("azure-llm profile %s runs on %s, not %s", profileName, strings.Join(sizes, ", "), sizeName)
	}
	if sizeName != "" {
		return sizeName
	}
	return sizes[0]
}

// ProfileEnv is the launcher environment of an Azure profile on a size: AZURE_LLM_RUNTIME picks another runtime of
// the same kind (a stray VAST_LLM_RUNTIME never changes an Azure session).
func ProfileEnv(doc py.Object, profileName, sizeName string, environ map[string]string) serving.Env {
	sizeName = PickSize(doc, profileName, sizeName)
	spec := py.Item(py.Item(doc, "vm_sizes"), sizeName)
	scoped := map[string]string{}
	if environ["AZURE_LLM_RUNTIME"] != "" {
		scoped["VAST_LLM_RUNTIME"] = environ["AZURE_LLM_RUNTIME"]
	}
	var values serving.Env
	if err := py.Catch(func() { values = serving.ProfileEnv(Derived(doc), profileName, scoped) }); err != nil {
		exception := err.(*py.Exception)
		if exception.Kind == "ValueError" {
			valueError("%s", strings.ReplaceAll(exception.Message, "VAST_LLM_RUNTIME", "AZURE_LLM_RUNTIME"))
		}
		panic(exception)
	}
	if values.Get("RUNTIME_KIND") == "llama.cpp" {
		values.Set("CUDA_ARCH", py.Str(py.Item(spec, "cuda_arch"))) // build only the size's GPU arch
	}
	var sizes []string
	for _, item := range py.List(py.Item(py.Item(py.Item(doc, "profiles"), profileName), "vm_sizes")) {
		sizes = append(sizes, py.Str(item))
	}
	values.Set("IMAGE", py.Str(py.Item(doc, "image")))
	values.Set("VM_SIZE", sizeName)
	values.Set("VM_SIZES", strings.Join(sizes, " "))
	values.Set("REGION", py.Str(py.Item(doc, "region")))
	values.Set("ADMIN_USER", py.Str(py.Item(doc, "admin_user")))
	values.Set("VCPUS", py.Str(py.Item(spec, "vcpus")))
	values.Set("MEMORY_GB", py.Str(py.Item(spec, "memory_gb")))
	values.Set("GPU", py.Str(py.Item(spec, "gpu")))
	values.Set("QUOTA_FAMILY", py.Str(py.Item(spec, "quota_family")))
	values.Set("VAST_PROFILE", py.Str(py.Item(py.Item(py.Item(doc, "profiles"), profileName), "vast_profile")))
	return values
}

// Provider is the azure Pi provider on port.
func Provider(doc py.Object, port string) py.Object {
	var result py.Object
	if err := py.Catch(func() { result = serving.Provider(Derived(doc), port, "Azure") }); err != nil {
		exception := err.(*py.Exception)
		if exception.Kind == "ValueError" {
			valueError("%s", strings.ReplaceAll(exception.Message, "VAST_LLM_PORT", "AZURE_LLM_PORT"))
		}
		panic(exception)
	}
	return result
}

// PiModels is the azure provider the installer merges into Pi: the repository's profiles and the serving profiles
// they name, validated.
func PiModels(repo, port string) py.Object {
	gpu := filepath.Join(repo, "tools/gpu")
	return Provider(Load(filepath.Join(gpu, "providers/azure/profiles.json"), filepath.Join(gpu,
		"providers/vast/profiles.json"), filepath.Join(gpu, "catalog/catalog.json")), port)
}

// ConfigPath is AZURE_LLM_CONFIG, else ~/.config/azure-llm/config.toml.
func ConfigPath(environ map[string]string, home string) string {
	if environ["AZURE_LLM_CONFIG"] != "" {
		return environ["AZURE_LLM_CONFIG"]
	}
	return filepath.Join(home, ".config/azure-llm/config.toml")
}

// tomlStr is str() of a TOML value as tomllib returns it.
func tomlStr(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case int64:
		return fmt.Sprint(v)
	case float64:
		return py.FloatStr(v)
	case bool:
		return py.Str(v)
	case time.Time:
		return v.Format("2006-01-02 15:04:05-07:00")
	}
	return fmt.Sprint(value)
}

// Config is the machine-local pin: exactly one subscription (ID and display name) the kit may create resources in.
func Config(path string) serving.Env {
	if !common.IsFile(path) {
		valueError("azure-llm: no subscription pinned: create %s (docs/azure-llm.md); nothing was created", path)
	}
	var data map[string]any
	if _, err := toml.Decode(common.ReadText(path), &data); err != nil {
		valueError("azure-llm: %s is not valid TOML (%s); nothing was created", path, err)
	}
	sub := py.Strip(tomlStr(data["subscription"]))
	subName := py.Strip(tomlStr(data["subscription_name"]))
	if sub == "" || subName == "" {
		valueError("azure-llm: set subscription and subscription_name in %s; nothing was created", path)
	}
	if !guid.MatchString(sub) {
		valueError("azure-llm: subscription in %s must be the subscription ID (a GUID); nothing was created", path)
	}
	if Production(subName) {
		valueError("azure-llm: refusing a production subscription (%s); nothing was created", subName)
	}
	regionText := py.Strip(tomlStr(data["region"]))
	if regionText != "" && !region.MatchString(regionText) {
		valueError("azure-llm: invalid region in %s", path)
	}
	return serving.NewEnv("SUBSCRIPTION", sub, "SUBSCRIPTION_NAME", subName, "REGION_OVERRIDE", regionText)
}

// CheckAccount checks `az account show --subscription <pinned id>`: the same ID and name as the pin, never production.
func CheckAccount(account any, pinned serving.Env) {
	if !py.IsDict(account) {
		valueError("azure-llm: unexpected az account show output; nothing was created")
	}
	accountName := py.Str(py.GetOr(account, "name", ""))
	if Production(accountName) {
		valueError("azure-llm: refusing a production subscription (%s); nothing was created", accountName)
	}
	if strings.ToLower(py.Str(py.GetOr(account, "id", ""))) != strings.ToLower(pinned.Get("SUBSCRIPTION")) {
		valueError("azure-llm: az resolved another subscription than the pinned one; nothing was created")
	}
	if accountName != pinned.Get("SUBSCRIPTION_NAME") {
		valueError("azure-llm: the pinned subscription is now named %s, not %s: update the config if that is right; "+
			"nothing was created", py.Repr(accountName), py.Repr(pinned.Get("SUBSCRIPTION_NAME")))
	}
	if state := py.Str(py.GetOr(account, "state", "Enabled")); state != "Enabled" {
		valueError("azure-llm: subscription %s is %s; nothing was created", accountName, py.Str(py.Get(account, "state")))
	}
}

func origin(address string) [2]string {
	parsed, err := url.Parse(address)
	if err != nil {
		return [2]string{"", address}
	}
	netloc := parsed.Host
	if parsed.User != nil {
		netloc = parsed.User.String() + "@" + netloc
	}
	return [2]string{strings.ToLower(parsed.Scheme), netloc}
}

// FetchItems reads the Retail Prices pages of a $filter query (at most pages), never leaving the API's host.
func FetchItems(deps kit.Deps, pricesURL, query string, pages int) []any {
	address := pricesURL + "?" + url.Values{"$filter": {query}}.Encode()
	home := origin(pricesURL)
	var items []any
	for address != "" && pages > 0 {
		// Only pages of the same API: a NextPageLink to another scheme or host (file://, elsewhere) is refused.
		if origin(address) != home {
			valueError("azure-llm: the Retail Prices API pointed to another host for its next page")
		}
		data := kit.URLOpen(deps.Client, address, 30*time.Second)
		page, err := jsonvalue.Loads(string(data))
		if err != nil {
			py.Raise("JSONDecodeError", "%s", err)
		}
		for _, item := range py.List(py.GetOr(page, "Items", []any{})) {
			if py.IsDict(item) {
				items = append(items, item)
			}
		}
		next, _ := py.Get(page, "NextPageLink").(string)
		address, pages = next, pages-1
	}
	return items
}

// Prices are the Linux pay-as-you-go prices per size ($/h by priority, spot or regular), sizes in the order found.
type Prices struct {
	Sizes []string
	Rates map[string]map[string]float64
}

// VMPrices reads the Linux pay-as-you-go prices of the Retail items: {"spot": $/h, "regular": $/h} per size, the
// newest meter winning.
func VMPrices(items []any) Prices {
	type key struct{ size, priority string }
	type found struct {
		start string
		price float64
	}
	var order []key
	seen := map[key]found{}
	for _, item := range items {
		if !py.Eq(py.Get(item, "type"), "Consumption") || !py.Eq(py.Get(item, "unitOfMeasure"), "1 Hour") ||
			strings.Contains(py.Str(py.GetOr(item, "productName", "")), "Windows") ||
			strings.Contains(py.Str(py.GetOr(item, "skuName", "")), "Low Priority") {
			continue
		}
		priority := "regular"
		if strings.HasSuffix(py.Str(py.GetOr(item, "skuName", "")), " Spot") {
			priority = "spot"
		}
		k := key{py.Str(py.Get(item, "armSkuName")), priority}
		start := py.Str(py.GetOr(item, "effectiveStartDate", ""))
		previous, exists := seen[k]
		if !exists || start >= previous.start {
			if !exists {
				order = append(order, k)
			}
			seen[k] = found{start, py.ToFloat(py.Or(py.Get(item, "retailPrice"), 0))}
		}
	}
	prices := Prices{Rates: map[string]map[string]float64{}}
	for _, k := range order {
		if prices.Rates[k.size] == nil {
			prices.Rates[k.size] = map[string]float64{}
			prices.Sizes = append(prices.Sizes, k.size)
		}
		prices.Rates[k.size][k.priority] = seen[k].price
	}
	return prices
}

// DiskTier is the Premium SSD tier that holds gb.
func DiskTier(gb int64) string {
	for _, tier := range DiskTiers {
		if gb <= tier.GB {
			return tier.Name
		}
	}
	return DiskTiers[len(DiskTiers)-1].Name
}

// DiskPrice is the tier's monthly price per hour (nil when the items do not list it).
func DiskPrice(items []any, tier string) *float64 {
	for _, item := range items {
		if py.Eq(py.Get(item, "productName"), "Premium SSD Managed Disks") &&
			py.Eq(py.Get(item, "meterName"), tier+" LRS Disk") && py.Eq(py.Get(item, "unitOfMeasure"), "1/Month") {
			price := py.ToFloat(py.Item(item, "retailPrice")) / hoursPerMonth
			return &price
		}
	}
	return nil
}

// LivePrices fetches the sizes' VM prices and the disk tier's in regionName.
func LivePrices(deps kit.Deps, pricesURL, regionName string, sizes []string, diskGB int64) (Prices, *float64) {
	var names []string
	for _, sizeName := range sizes {
		names = append(names, "armSkuName eq '"+sizeName+"'")
	}
	vms := VMPrices(FetchItems(deps, pricesURL, "serviceName eq 'Virtual Machines' and armRegionName eq '"+regionName+
		"' and priceType eq 'Consumption' and ("+strings.Join(names, " or ")+")", 20))
	tier := DiskTier(diskGB)
	disk := DiskPrice(FetchItems(deps, pricesURL, "serviceName eq 'Storage' and armRegionName eq '"+regionName+
		"' and priceType eq 'Consumption' and skuName eq '"+tier+" LRS'", 20), tier)
	return vms, disk
}

// SetupMinutes is vast-llm's setup estimate at the kit's download_mbps and the size's vCPUs, plus Azure's VM boot.
func SetupMinutes(doc py.Object, profileName, sizeName string) float64 {
	return serving.SetupMinutes(Derived(doc), profileName, py.Float(py.Item(doc, "download_mbps")),
		py.Float(py.Item(py.Item(py.Item(doc, "vm_sizes"), sizeName), "vcpus"))) + bootExtraMinutes
}

func baseProfile(doc py.Object, profileName string) any {
	return py.Item(py.Item(py.Item(doc, "vast"), "profiles"),
		py.Str(py.Item(py.Item(py.Item(doc, "profiles"), profileName), "vast_profile")))
}

// OfferTable is the profile's sizes with READY (minutes until the model answers) and the spot and on-demand prices of
// setup plus hours of use, VM and disk.
func OfferTable(doc py.Object, profileName string, hours float64, regionName string, prices Prices, disk *float64) string {
	base := baseProfile(doc, profileName)
	diskGB := py.Int(py.Item(base, "disk_gb"))
	diskText := " (price not found)"
	diskValue := 0.0
	if disk != nil {
		diskText = " at $" + py.Format(*disk, ".3f") + "/h"
		diskValue = *disk
	}
	h := py.G(hours)
	lines := []string{
		fmt.Sprintf("[azure-llm] %s in %s: Linux pay-as-you-go, public Retail Prices API (USD, list prices; your "+
			"agreement may differ); disk: %s Premium SSD for %d GB%s", profileName, regionName, DiskTier(diskGB), diskGB,
			diskText),
		fmt.Sprintf("[azure-llm] READY: estimated minutes until the model answers (VM boot, setup at ~%s Mb/s, load); "+
			"$ +%sh: setup + %s h of use, VM + disk", py.Str(py.Item(doc, "download_mbps")), h, h),
		strings.Join([]string{py.Format("SIZE", "38"), py.Format("GPU", "22"), py.Format("vCPU", ">4"),
			py.Format("RAM GB", ">6"), py.Format("READY", ">6"), py.Format("SPOT $/h", ">8"),
			py.Format("SPOT +"+h+"h", ">9"), py.Format("ON-DEM $/h", ">10"), py.Format("ON-DEM +"+h+"h", ">11")}, " "),
	}
	for _, item := range py.List(py.Item(py.Item(py.Item(doc, "profiles"), profileName), "vm_sizes")) {
		sizeName := py.Str(item)
		spec := py.Item(py.Item(doc, "vm_sizes"), sizeName)
		ready := SetupMinutes(doc, profileName, sizeName)
		row := prices.Rates[sizeName]
		cell := func(priority string) (string, string) {
			price, ok := row[priority]
			if !ok {
				return "?", "?"
			}
			hourly := price + diskValue
			return py.Format(price, ".3f"), py.Format(hourly*(ready/60+hours), ".2f")
		}
		spot, spotTotal := cell("spot")
		regular, regularTotal := cell("regular")
		lines = append(lines, fmt.Sprintf("%s %s %s %s %sm %s %s %s %s", py.Format(sizeName, "38"),
			py.Format(py.Slice(py.Str(py.Item(spec, "gpu")), 0, 22), "22"), py.Format(py.Item(spec, "vcpus"), ">4"),
			py.Format(py.Item(spec, "memory_gb"), ">6"), py.Format(ready, ">4.0f"), py.Format(spot, ">8"),
			py.Format(spotTotal, ">9"), py.Format(regular, ">10"), py.Format(regularTotal, ">11")))
	}
	lines = append(lines, "[azure-llm] spot (default) can be evicted at any time; azure-llm up --on-demand rents the "+
		"regular price")
	return strings.Join(lines, "\n")
}

// Hourly is the size's VM plus disk price per hour at priority ("" when unknown).
func Hourly(deps kit.Deps, pricesURL string, doc py.Object, profileName, sizeName, priority, regionName string) string {
	base := baseProfile(doc, profileName)
	prices, disk := LivePrices(deps, pricesURL, regionName, []string{sizeName}, py.Int(py.Item(base, "disk_gb")))
	vm, ok := prices.Rates[sizeName][priority]
	if !ok {
		return ""
	}
	diskValue := 0.0
	if disk != nil {
		diskValue = *disk
	}
	return py.Format(vm+diskValue, ".4f")
}

// SKUCheck reads `az vm list-skus --all`: the size is offered here and not restricted for the subscription; it
// returns the zone to create the VM in (the lowest unrestricted offered one, "" without zones).
func SKUCheck(skus any, sizeName, regionName string) string {
	var rows []any
	if list, ok := skus.([]any); ok {
		for _, row := range list {
			if py.IsDict(row) && py.Eq(py.Get(row, "name"), sizeName) {
				rows = append(rows, row)
			}
		}
	}
	if len(rows) == 0 {
		valueError("azure-llm: %s is not offered in this region to the pinned subscription; nothing was created", sizeName)
	}
	var restrictions []any
	for _, row := range rows {
		for _, r := range py.OrList(py.Get(row, "restrictions")) {
			if py.IsDict(r) {
				restrictions = append(restrictions, r)
			}
		}
	}
	reasons := func(kind string) []string {
		set := map[string]bool{}
		for _, r := range restrictions {
			if py.Eq(py.Get(r, "type"), kind) {
				set[py.Str(py.Get(r, "reasonCode"))] = true
			}
		}
		var out []string
		for reason := range set {
			out = append(out, reason)
		}
		sort.Strings(out)
		return out
	}
	if location := reasons("Location"); len(location) > 0 {
		valueError("azure-llm: %s is restricted for the pinned subscription here (%s): ask for access to the size, or "+
			"pick another; nothing was created", sizeName, strings.Join(location, ", "))
	}
	offered := map[string]bool{}
	for _, row := range rows {
		for _, info := range py.OrList(py.Get(row, "locationInfo")) {
			if py.IsDict(info) && strings.ToLower(py.Str(py.GetOr(info, "location", ""))) == strings.ToLower(regionName) {
				for _, zone := range py.OrList(py.Get(info, "zones")) {
					offered[py.Str(zone)] = true
				}
			}
		}
	}
	if len(offered) == 0 {
		return ""
	}
	restricted := map[string]bool{}
	for _, r := range restrictions {
		if py.Eq(py.Get(r, "type"), "Zone") {
			for _, zone := range py.OrList(py.Get(py.Or(py.Get(r, "restrictionInfo"), py.NewObject()), "zones")) {
				restricted[py.Str(zone)] = true
			}
		}
	}
	var free, all []string
	for zone := range offered {
		all = append(all, zone)
		if !restricted[zone] {
			free = append(free, zone)
		}
	}
	sort.Slice(free, func(i, j int) bool {
		a, b := py.RuneLen(free[i]), py.RuneLen(free[j])
		return a < b || a == b && free[i] < free[j]
	})
	if len(free) == 0 {
		sort.Strings(all)
		valueError("azure-llm: %s is restricted in every zone it is offered in here (%s: %s): ask for access to the "+
			"size, or pick another; nothing was created", sizeName, strings.Join(all, ", "), strings.Join(reasons("Zone"), ", "))
	}
	return free[0]
}

// QuotaCheck checks enough free vCPUs: spot draws on the regional low-priority quota; regular on the family and
// regional ones.
func QuotaCheck(usage any, family string, vcpus int64, priority string) string {
	list, ok := usage.([]any)
	if !ok {
		valueError("azure-llm: unexpected az vm list-usage output")
	}
	byName := map[string]any{}
	for _, row := range list {
		if py.IsDict(row) {
			byName[py.Str(py.Get(py.Or(py.Get(row, "name"), py.NewObject()), "value"))] = row
		}
	}
	wanted := []string{family, "cores"}
	if priority == "spot" {
		wanted = []string{"lowPriorityCores"}
	}
	var lines []string
	for _, quota := range wanted {
		row, found := byName[quota]
		if !found {
			valueError("azure-llm: quota %s not found in this region; nothing was created", quota)
		}
		free := py.Int(py.Or(py.Get(row, "limit"), 0)) - py.Int(py.Or(py.Get(row, "currentValue"), 0))
		if free < vcpus {
			valueError("azure-llm: quota %s has %d free vCPUs, the size needs %d: request a quota increase "+
				"(docs/azure-llm.md); nothing was created", quota, free, vcpus)
		}
		lines = append(lines, fmt.Sprintf("%s %d free", quota, free))
	}
	return strings.Join(lines, ", ")
}

// Leftovers are the resources still in group or tagged with its session.
func Leftovers(resources any, group string) []string {
	list, ok := resources.([]any)
	if !ok {
		valueError("azure-llm: unexpected az resource list output")
	}
	found := []string{}
	for _, row := range list {
		if !py.IsDict(row) {
			continue
		}
		tags := py.Or(py.Get(row, "tags"), py.NewObject())
		if strings.ToLower(py.Str(py.GetOr(row, "resourceGroup", ""))) == strings.ToLower(group) ||
			py.Eq(py.Get(tags, "azure-llm-session"), group) {
			found = append(found, py.Str(py.GetOr(row, "type", "?"))+" "+py.Str(py.GetOr(row, "name", "?")))
		}
	}
	return found
}

// VMState is running, deallocated, stopped, starting, deleting... from `az vm get-instance-view` (PowerState/*).
func VMState(view any) string {
	var statuses []any
	if py.IsDict(view) {
		statuses = py.OrList(py.Get(py.Or(py.Get(py.Or(view, py.NewObject()), "instanceView"), py.NewObject()), "statuses"))
	}
	var codes []string
	for _, status := range statuses {
		if py.IsDict(status) {
			codes = append(codes, py.Str(py.GetOr(status, "code", "")))
		}
	}
	if slices.Contains(codes, "ProvisioningState/deleting") {
		return "deleting"
	}
	for _, code := range codes {
		if strings.HasPrefix(code, "PowerState/") {
			return strings.SplitN(code, "/", 2)[1]
		}
	}
	return "unknown"
}

// Workspace is the VM's /workspace script: the local NVMe disk when it has an empty one, else the OS disk; then the
// kit's user owns it, and CUDA joins the PATH of SSH sessions.
const Workspace = `#!/bin/bash
# azure-llm: /workspace on the VM's local NVMe disk when it has an empty one (fast, not billed, gone with the VM),
# else on the OS disk; then the kit's user owns it. CUDA joins the PATH of SSH sessions (pam_env reads /etc/environment).
set -eu
user=$1
mkdir -p /workspace
if ! mountpoint -q /workspace; then
  disk=''
  for dev in $(lsblk -dnpo NAME,TYPE | awk '$2 == "disk" && $1 ~ /nvme/ {print $1}'); do
    case "$(lsblk -dno MODEL "$dev")" in *Direct*Disk*) ;; *) continue ;; esac  # remote disks are "NVMe Accelerator"
    [ "$(lsblk -no NAME "$dev" | wc -l)" = 1 ] || continue                     # partitioned: the OS disk or in use
    if blkid -p "$dev" >/dev/null 2>&1; then continue; fi                         # already holds a filesystem
    disk=$dev; break
  done
  if [ -n "$disk" ]; then mkfs.ext4 -q -F -L azure-llm "$disk" && mount -o noatime "$disk" /workspace; fi
fi
chown "$user:$user" /workspace
if [ -d /usr/local/cuda/bin ] && ! grep -q /usr/local/cuda/bin /etc/environment; then
  sed -i 's|^PATH="|PATH="/usr/local/cuda/bin:|' /etc/environment
fi
`

// CloudInit is the VM's custom data: what the shared instance scripts need beyond the image.
func CloudInit(doc py.Object) string {
	var script []string
	for _, line := range py.SplitLines(Workspace) {
		if line != "" {
			line = "      " + line
		}
		script = append(script, line)
	}
	adminUser := py.Str(py.Item(doc, "admin_user"))
	return "#cloud-config\n" +
		"# azure-llm: the shared vast-llm instance scripts run as " + adminUser + " under /workspace/vast-llm.\n" +
		"package_update: true\n" +
		"packages: [supervisor, python3-venv, python3-pip, cmake, build-essential, curl, lsof]\n" +
		"write_files:\n" +
		"  - path: /usr/local/sbin/azure-llm-workspace\n" +
		"    permissions: '0755'\n" +
		"    content: |\n" +
		strings.Join(script, "\n") + "\n" +
		"runcmd:\n" +
		"  - [/usr/local/sbin/azure-llm-workspace, " + adminUser + "]\n" +
		"  - [touch, /var/lib/azure-llm-ready]\n"
}

// RGName is the session's resource group: azure-llm-<profile>-<UTC stamp>, at most 90 characters.
func RGName(profileName string, now time.Time) string {
	return py.Slice("azure-llm-"+profileName+"-"+now.UTC().Format("20060102-150405"), 0, 90)
}

// GuardTime is the daily auto-shutdown backstop (UTC hhmm), ten minutes after the deadline epoch; a deadline more than
// MaxHours from now is refused (it would wrap to a time that comes sooner).
func GuardTime(epoch int64, now float64) string {
	if float64(epoch)-now > MaxHours*3600 {
		valueError("azure-llm: the deadline must stay within %d h from now (the auto-shutdown backstop is daily)", MaxHours)
	}
	return time.Unix(epoch+BackstopDelay, 0).UTC().Format("1504")
}

// PiSync merges the azure provider into Pi's models.json and says so.
func PiSync(deps kit.Deps, doc py.Object) {
	environ := deps.Env()
	agent := deps.AgentDir()
	target := filepath.Join(agent, "models.json")
	release := common.ConfigurationLock(environ, []string{agent})
	defer release()
	before := common.Fingerprint(target)
	current := common.ReadObject(target)
	port, ok := environ["AZURE_LLM_PORT"]
	if !ok {
		port = "18082"
	}
	merged := common.MergeModels(current, Provider(doc, port), "azure")
	if !py.Eq(current, merged) {
		common.WritePrivate(target, common.DumpsIndent(merged), 0o600, before)
	}
	release()
	fmt.Fprintln(deps.Stdout, "Pi azure provider synchronized (existing values preserved)")
}

// Main runs loomgpu profiles azure (formerly azure-profiles) with argv (without the program name): its exit code.
func Main(argv []string, deps kit.Deps) int {
	deps = deps.Fill()
	return kit.Run(deps.Stderr, []string{"ValueError", "OSError", "KeyError", "IndexError"}, func() int {
		return run(argv, deps)
	})
}

func loadStdin(deps kit.Deps) any {
	value, err := jsonvalue.Loads(kit.ReadStdin(deps.Stdin))
	if err != nil {
		py.Raise("JSONDecodeError", "%s", err)
	}
	return value
}

func run(args []string, deps kit.Deps) int {
	environ := deps.Env()
	out := deps.Stdout
	kitDir := deps.Kit
	if kitDir == "" {
		kitDir = filepath.Join(deps.Home(), ".local/share", KitName)
	}
	paths := KitPaths(environ, kitDir)
	pricesURL := environ["AZURE_LLM_PRICES_URL"]
	if pricesURL == "" {
		pricesURL = DefaultPricesURL
	}
	config := func() serving.Env { return Config(ConfigPath(environ, deps.Home())) }
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	switch command {
	case "config":
		fmt.Fprintln(out, config().Shell())
		return 0
	case "check-account":
		account := loadStdin(deps)
		CheckAccount(account, config())
		return 0
	case "sku-check":
		skus := loadStdin(deps)
		fmt.Fprintln(out, SKUCheck(skus, kit.Arg(args, 1), kit.Arg(args, 2)))
		return 0
	case "leftovers":
		found := Leftovers(loadStdin(deps), kit.Arg(args, 1))
		fmt.Fprintln(out, strings.Join(found, "\n"))
		if len(found) > 0 {
			return 3
		}
		return 0
	case "vm-state":
		fmt.Fprintln(out, VMState(loadStdin(deps)))
		return 0
	case "guard-time":
		now := deps.Now()
		fmt.Fprintln(out, GuardTime(py.Int(kit.Arg(args, 1)), float64(now.UnixNano())/1e9))
		return 0
	case "rg-name":
		fmt.Fprintln(out, RGName(kit.Arg(args, 1), deps.Now()))
		return 0
	}
	doc := Load(paths.Profiles, paths.VastProfiles, common.CatalogPath(environ, paths.Generic))
	defaultName := py.Str(py.Item(doc, "default"))
	switch command {
	case "list":
		profiles := py.Item(doc, "profiles").(py.Object)
		for _, profileName := range profiles.Keys() {
			p, _ := profiles.Get(profileName)
			mark := " "
			if profileName == defaultName {
				mark = "*"
			}
			var sizes []string
			for _, item := range py.List(py.Item(p, "vm_sizes")) {
				sizes = append(sizes, py.Str(item))
			}
			fmt.Fprintf(out, "%s %s %s\n    %s\n", mark, py.Format(profileName, "30"), strings.Join(sizes, ", "),
				py.Str(py.GetOr(p, "description", "")))
		}
	case "env":
		profileName := defaultName
		if len(args) > 1 {
			profileName = args[1]
		}
		sizeName := ""
		if len(args) > 2 {
			sizeName = args[2]
		}
		fmt.Fprintln(out, ProfileEnv(doc, profileName, sizeName, environ).Shell())
	case "manifest":
		fmt.Fprintln(out, common.DumpsWith(serving.Manifest(Derived(doc), kit.Arg(args, 1)), jsonout.Options{Indent: 2}))
	case "offers":
		profileName := defaultName
		if len(args) > 1 && args[1] != "" {
			profileName = args[1]
		}
		hours := 2.0
		if len(args) > 2 {
			hours = py.ParseFloat(args[2])
		}
		PickSize(doc, profileName, "")
		regionName := py.Str(py.Item(doc, "region"))
		if len(args) > 3 && args[3] != "" {
			regionName = args[3]
		}
		var sizes []string
		for _, item := range py.List(py.Item(py.Item(py.Item(doc, "profiles"), profileName), "vm_sizes")) {
			sizes = append(sizes, py.Str(item))
		}
		prices, disk := LivePrices(deps, pricesURL, regionName, sizes, py.Int(py.Item(baseProfile(doc, profileName), "disk_gb")))
		fmt.Fprintln(out, OfferTable(doc, profileName, hours, regionName, prices, disk))
	case "price":
		profileName := kit.Arg(args, 1)
		sizeName := PickSize(doc, profileName, kit.Arg(args, 2))
		priority := kit.Arg(args, 3)
		regionName := py.Str(py.Item(doc, "region"))
		if len(args) > 4 {
			regionName = args[4]
		}
		fmt.Fprintln(out, Hourly(deps, pricesURL, doc, profileName, sizeName, priority, regionName))
	case "setup-minutes":
		profileName := kit.Arg(args, 1)
		sizeName := ""
		if len(args) > 2 {
			sizeName = args[2]
		}
		fmt.Fprintln(out, py.RoundInt(SetupMinutes(doc, profileName, PickSize(doc, profileName, sizeName))))
	case "quota-check":
		usage := loadStdin(deps)
		spec := py.Item(py.Item(doc, "vm_sizes"), kit.Arg(args, 1))
		family := py.Item(spec, "quota_family")
		vcpus := py.Int(py.Item(spec, "vcpus"))
		fmt.Fprintln(out, QuotaCheck(usage, py.Str(family), vcpus, kit.Arg(args, 2)))
	case "cloud-init":
		fmt.Fprint(out, CloudInit(doc))
	case "pi-sync":
		PiSync(deps, doc)
	default:
		valueError("Expected list, env, manifest, offers, price, setup-minutes, config, check-account, sku-check, " +
			"quota-check, leftovers, vm-state, guard-time, rg-name, cloud-init or pi-sync")
	}
	return 0
}
