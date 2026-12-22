package lane

// Author-aware review (#415): a review start names the authors of the work it reviews (--for <lane>, --author
// <vendor>), and no route of the authors' vendor is taken, on the walk or on a pinned path (docs/principles.md,
// principle 8), but a chain entry marked same_vendor_fallback, which the walk takes only once no cross-vendor
// subscription entry is eligible, before any metered one (owner, 2026-12-22). The vendor of a route is its model's
// family, whatever the harness: agy serves gemini and claude models.

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// The vendors a model family tells; VendorOther is any other family (e.g. a self-hosted model).
const (
	VendorAnthropic = "anthropic"
	VendorGoogle    = "google"
	VendorOpenAI    = "openai"
	VendorOther     = "other"
)

// KnownVendors are the vendors a model family or a provider path segment tells.
var KnownVendors = []string{VendorAnthropic, VendorGoogle, VendorOpenAI}

// modelFamilies are the families each known vendor's model names start with ("<family>" or "<family>-..."); the
// Claude aliases (opus, sonnet, haiku, fable) are Anthropic's.
var modelFamilies = [][2]string{{"claude", VendorAnthropic}, {"opus", VendorAnthropic}, {"sonnet", VendorAnthropic},
	{"haiku", VendorAnthropic}, {"fable", VendorAnthropic}, {"gemini", VendorGoogle}, {"gpt", VendorOpenAI}}

// oSeries is OpenAI's reasoning family: o1, o3, o4-mini and the like.
var oSeries = regexp.MustCompile(`^o[0-9]+(-.*)?$`)

// familyVendor is the vendor a model name's family tells; "" for another family.
func familyVendor(name string) string {
	for _, family := range modelFamilies {
		if name == family[0] || strings.HasPrefix(name, family[0]+"-") {
			return family[1]
		}
	}
	if oSeries.MatchString(name) {
		return VendorOpenAI
	}
	return ""
}

// ModelVendor is a model's vendor, from its family whatever the harness (claude-* anthropic, gemini-* google, gpt-*
// and o<N> openai; a context suffix such as [1m] aside) or a provider path segment naming a vendor
// (openrouter/openai/..., anthropic/claude-...): VendorOther for a model of no known family and no vendor segment; ""
// for no model, or one whose family and segments disagree.
func ModelVendor(model string) string {
	text := strings.ToLower(strings.TrimSpace(model))
	if text == "" || hasSpace(text) {
		return ""
	}
	segments := strings.Split(text, "/")
	name := segments[len(segments)-1]
	if index := strings.LastIndex(name, ":"); index > 0 { // a Pi thinking suffix
		name = name[:index]
	}
	if index := strings.Index(name, "["); index > 0 && strings.HasSuffix(name, "]") { // a context suffix: opus[1m]
		name = name[:index]
	}
	told := map[string]bool{}
	if vendor := familyVendor(name); vendor != "" {
		told[vendor] = true
	}
	for _, segment := range segments[:len(segments)-1] {
		if contains(KnownVendors, segment) {
			told[segment] = true
		}
	}
	switch len(told) {
	case 0:
		return VendorOther
	case 1:
		for vendor := range told {
			return vendor
		}
	}
	return ""
}

// harnessVendors are the vendors a harness's own default model can be, for a write or coordinator route without a
// model (the coverage check, and a --for lane on a single-vendor harness): agy serves gemini and claude models.
var harnessVendors = map[string][]string{"claude": {VendorAnthropic}, "codex": {VendorOpenAI},
	"agy": {VendorGoogle, VendorAnthropic}}

// harnessVendor is the vendor of a model run on a harness: its family's, else a single-vendor harness's (claude
// anthropic, codex openai) for no model or one of no known family; on agy and pi that stays ModelVendor's ("" for no
// model, VendorOther for an unknown family).
func harnessVendor(kind, model string) string {
	vendor := ModelVendor(model)
	if vendors := harnessVendors[kind]; len(vendors) == 1 &&
		(strings.TrimSpace(model) == "" || vendor == VendorOther) {
		return vendors[0]
	}
	return vendor
}

// routeVendors are the vendors a route can produce: its model's (a single-vendor harness's for one of no known
// family); without a model, its harness's ("" when the model's vendor cannot be told).
func routeVendors(route Route) []string {
	if route.Model != "" {
		return []string{harnessVendor(route.Kind, route.Model)}
	}
	if vendors, ok := harnessVendors[route.Kind]; ok {
		return vendors
	}
	return []string{VendorOther}
}

// checkedReviewVendors refuses a review-class role's chain entry whose vendor cannot be told from its model: a start
// could not skip its authors' vendor on it.
func checkedReviewVendors(where, role string, chain []Route) error {
	for number, route := range chain {
		if vendor := ModelVendor(route.Model); vendor == "" || vendor == VendorOther {
			why := "it names no model"
			if route.Model != "" {
				why = fmt.Sprintf("model %s is of no known family", route.Model)
				if vendor == "" {
					why = fmt.Sprintf("model %s names two vendors", route.Model)
				}
			}
			return Fail("%s: role %s's route %d (%s): %s, so its vendor cannot be told and a review start could not "+
				"skip its authors' vendor on it: name a model of a known family (claude-* anthropic, gemini-* google, "+
				"gpt-* openai, or a vendor path segment such as openrouter/openai/...)", where, role, number+1,
				route.Shown(), why)
		}
	}
	return nil
}

// checkedCoverage refuses a table where a review-class role's chain has no subscription entry of another vendor than
// one a write-class or coordinator-class chain can produce: that work could then only be reviewed by its own vendor
// or a metered route. Each review-class role is checked; without one every review start is refused anyway.
func checkedCoverage(path string, chains Chains) error {
	var producers []string
	for _, role := range chains.Order {
		if class := chains.Class[role]; class == ClassWrite || class == ClassCoordinator {
			producers = append(producers, role)
		}
	}
	for _, reviewer := range chains.OfClass(ClassReview) {
		if err := checkedCovers(path, chains, reviewer, producers); err != nil {
			return err
		}
	}
	return nil
}

// checkedCovers is checkedCoverage for one review-class role.
func checkedCovers(path string, chains Chains, reviewer string, producers []string) error {
	review := chains.Get(reviewer)
	for _, role := range producers {
		for number, route := range chains.Get(role) {
			for _, vendor := range routeVendors(route) {
				if vendor == "" {
					return Fail("%s: [roles.%s] route %d (%s): model %s names two vendors, so the review coverage "+
						"cannot be checked: name one", path, role, number+1, route.Shown(), route.Model)
				}
				if !reviewCovers(review, vendor) {
					return Fail("%s: vendor %s (role %s's route %d, %s) is not covered: role %s's chain has no "+
						"subscription route of another vendor, so that work could only be reviewed by its own vendor "+
						"or a metered route; add one to [[roles.%s.routes]] (docs/principles.md, principle 8)", path,
						vendor, role, number+1, route.Shown(), reviewer, reviewer)
				}
			}
		}
	}
	return nil
}

// reviewCovers is whether the review chain has a subscription entry of another vendor than vendor.
func reviewCovers(review []Route, vendor string) bool {
	for _, route := range review {
		var pi *PiRoute
		if route.Kind == "pi" {
			pi = PiRouteOf(route.Model)
		}
		if !MeteredRoute(route.Kind, pi) && ModelVendor(route.Model) != vendor {
			return true
		}
	}
	return false
}

// authorValue is a valid --author value.
var authorValue = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// listValues are an option's comma-separated values, each occurrence's.
func listValues(flag string, given []string) ([]string, error) {
	var out []string
	for _, value := range given {
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				return nil, Fail("%s takes a comma-separated list with no empty item, not %s", flag, jsonvalue.Quote(value))
			}
			out = append(out, item)
		}
	}
	return out, nil
}

// laneModel is the harness and model a lane's record names: its start record here, its pointer (a lane on another
// machine) or its newest archive; found false when no lane of that name is recorded here.
func laneModel(lane string) (kind, model, where string, found bool) {
	if record := StartRecord(lane); record != nil {
		return record.Str("kind"), record.Str("model"), "its start record", true
	}
	if pointer := Pointer(lane); pointer != nil {
		return pointer.Str("kind"), pointer.Str("model"), "its pointer (it runs on " + pointer.Str("machine") + ")", true
	}
	for _, directory := range Archived(lane) {
		for _, name := range []string{shared.LaneFiles[".lane"], shared.LaneFiles[".forward"]} {
			if record := readJSON(filepath.Join(directory, shared.LaneMeta, name)); record != nil {
				return record.Str("kind"), record.Str("model"), "its archive " + directory, true
			}
		}
	}
	return "", "", "", false
}

// ResolveAuthors are a review start's authors: the vendors of the --for lanes' models and the --author values, each
// once in order, and the --for lanes. A lane on claude or codex with no model, or one of no known family, is that
// harness's vendor; one recorded elsewhere with no model, or with one that names two vendors, is refused.
func ResolveAuthors(forGiven, authorGiven []string) (vendors, lanes []string, err error) {
	if lanes, err = listValues("--for", forGiven); err != nil {
		return nil, nil, err
	}
	given, err := listValues("--author", authorGiven)
	if err != nil {
		return nil, nil, err
	}
	add := func(vendor string) {
		if !contains(vendors, vendor) {
			vendors = append(vendors, vendor)
		}
	}
	for _, lane := range lanes {
		if !LaneName.MatchString(lane) {
			return nil, nil, Fail("--for %s: no lane name (lowercase kebab, at most 32 characters)", lane)
		}
		if pending := PendingPointer(lane); pending != nil {
			// A forwarded start of that name is not confirmed yet: an older archive of the name would tell another
			// lane's vendor (#407).
			return nil, nil, Fail("--for %s: its start forwarded to %s is still pending: resolve it with %s status "+
				"first, or pass its authors' vendor with --author %s", lane, pending.Value("machine"), Tool,
				strings.Join(KnownVendors, "|"))
		}
		kind, model, where, found := laneModel(lane)
		if !found {
			return nil, nil, Fail("--for %s: no lane of that name is recorded here (live, forwarded or archived): "+
				"pass its authors' vendor with --author %s instead", lane, strings.Join(KnownVendors, "|"))
		}
		vendor := harnessVendor(kind, model)
		if vendor == "" {
			what := "records no model"
			if model != "" {
				what = fmt.Sprintf("records model %s, which names two vendors", model)
			}
			return nil, nil, Fail("--for %s: %s %s, so its vendor cannot be told: pass it with --author %s instead",
				lane, where, what, strings.Join(KnownVendors, "|"))
		}
		add(vendor)
	}
	for _, value := range given {
		value = strings.ToLower(value)
		if !authorValue.MatchString(value) {
			return nil, nil, Fail("--author %s: a vendor is %s or another one's name (letters, digits, ._-)", value,
				strings.Join(KnownVendors, ", "))
		}
		add(value)
	}
	return vendors, lanes, nil
}

// authorsNamed is how a refusal names the authors: their vendors and the --for lanes.
func authorsNamed(vendors, lanes []string) string {
	text := "vendor " + strings.Join(vendors, ", ")
	if len(vendors) > 1 {
		text = "vendors " + strings.Join(vendors, ", ")
	}
	if len(lanes) > 0 {
		text += " (--for " + strings.Join(lanes, ",") + ")"
	}
	return text
}

// authorsWhy is why a walk skips an entry of the authors' vendor.
func authorsWhy(vendor string) string {
	return "vendor " + vendor + " is the authors' (principle 8)"
}

// textList is a record's list of strings; nil for anything else.
func textList(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range items {
		if text, ok := item.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return out
}
