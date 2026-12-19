// Package eval is loomgpu eval (formerly gpu-eval, #334), the port of tools/gpu/eval (run_eval.py and tasks.py): the
// GPU kits' agentic quality eval against a Pi model ID of any provider. Each of its twelve tasks has a seeded, offline
// fixture generator (Python's random.Random, so the files are the Python's to the byte), a strict-but-fair automatic
// checker of the final text or the workspace files, and a documented expected answer with a reference solution (for
// self-tests).
package eval

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

// CheckResult is a checker's verdict.
type CheckResult struct {
	Passed bool
	Detail string
}

// Task is one eval task.
type Task struct {
	ID              string
	Category        string
	Description     string
	Prompt          string
	ExpectedDoc     string
	Setup           func(workdir string) error
	Check           func(text, workdir string) CheckResult
	ReferenceAnswer string
	ReferenceApply  func(workdir string) error
	NoTools         bool
	AttachFiles     []string
}

// Answer extraction and formatting helpers.

var answerLine = regexp.MustCompile(`(?i)^[` + py.SpaceClass + "*_`>#-]*ANSWER[" + py.SpaceClass + "*_`]*:[" +
	py.SpaceClass + "*_`]*(.+?)[" + py.SpaceClass + "*_`]*$")

// ExtractAnswer is the value on the last "ANSWER: ..." line (case-insensitive), stripped of outer markdown; "" when
// there is none (the Python's None).
func ExtractAnswer(text string) (string, bool) {
	found, ok := "", false
	for _, raw := range py.SplitLines(text) {
		line := py.Strip(raw)
		if line == "" {
			continue
		}
		match := answerLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		value := py.Strip(match[1])
		// Strip wrapping quotes and any residual markdown emphasis/backticks around the value.
		for {
			previous := value
			value = strings.Trim(value, " \t*_`")
			runes := []rune(value)
			if len(runes) >= 2 && runes[0] == runes[len(runes)-1] && (runes[0] == '"' || runes[0] == '\'') {
				value = py.Strip(string(runes[1 : len(runes)-1]))
			}
			if value == previous {
				break
			}
		}
		if value != "" {
			found, ok = value, true
		}
	}
	return found, ok
}

var (
	currencyPrefix = py.Pattern(`(?i)^(?:EUR|USD|€|\$)\s*`)
	unitSuffix     = py.Pattern(`(?i)\s*(?:EUR|USD|€|\$|kg|g|ms|hours?|h|%)$`)
)

// ParseNumber parses a numeric answer, tolerating currency symbols, unit suffixes (kg, EUR), thousand commas and
// trailing punctuation; ok is false when it is no finite number.
func ParseNumber(raw string) (float64, bool) {
	cleaned := py.Strip(raw)
	for {
		previous := cleaned
		cleaned = strings.TrimRight(strings.Trim(cleaned, " \t*_`\"'"), ".,;:")
		if cleaned == previous {
			break
		}
	}
	cleaned = currencyPrefix.ReplaceAllString(cleaned, "")
	cleaned = unitSuffix.ReplaceAllString(cleaned, "")
	cleaned = strings.TrimRight(strings.Trim(cleaned, " \t*_`\"'"), ".,;:")
	cleaned = strings.ReplaceAll(strings.ReplaceAll(cleaned, ",", ""), " ", "")
	var value float64
	if py.Catch(func() { value = py.ParseFloat(cleaned) }) != nil {
		return 0, false
	}
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return 0, false
	}
	return value, true
}

func f2(value float64) string { return py.Format(value, ".2f") }

// CheckNumericAnswer accepts an ANSWER within tol of expected.
func CheckNumericAnswer(text string, expected, tol float64, label string) CheckResult {
	raw, ok := ExtractAnswer(text)
	if !ok {
		return CheckResult{false, "missing final 'ANSWER: <value>' line"}
	}
	value, ok := ParseNumber(raw)
	if !ok {
		return CheckResult{false, "could not parse numeric answer from " + py.Repr(raw)}
	}
	diff := math.Abs(value - expected)
	if diff <= tol {
		return CheckResult{true, fmt.Sprintf("%s=%s (expected %s, diff %s)", label, f2(value), f2(expected),
			py.Format(diff, ".4f"))}
	}
	return CheckResult{false, fmt.Sprintf("%s=%s != expected %s (tol %s)", label, f2(value), f2(expected), py.FloatStr(tol))}
}

// CheckTokenAnswer accepts an ANSWER equal to expected (case-insensitively unless caseSensitive).
func CheckTokenAnswer(text, expected string, caseSensitive bool) CheckResult {
	raw, ok := ExtractAnswer(text)
	if !ok {
		return CheckResult{false, "missing final 'ANSWER: <value>' line"}
	}
	got := strings.Trim(py.Strip(raw), "`\"'.,;: ")
	target := py.Strip(expected)
	match := got == target
	if !caseSensitive {
		match = pyLower(got) == pyLower(target)
	}
	if match {
		return CheckResult{true, "matched " + py.Repr(expected)}
	}
	return CheckResult{false, fmt.Sprintf("got %s, expected %s", py.Repr(got), py.Repr(expected))}
}

func pyLower(text string) string { return strings.ToLower(text) }

// CSV is Python's csv.writer: fields joined by ",", a field quoted when it holds a comma, a quote or a line break,
// each row ended by \r\n.
func csvLine(fields ...any) string {
	texts := make([]string, len(fields))
	for index, field := range fields {
		var text string
		switch v := field.(type) {
		case string:
			text = v
		case float64:
			text = py.FloatStr(v)
		default:
			text = fmt.Sprint(v)
		}
		if strings.ContainsAny(text, ",\"\r\n") {
			text = `"` + strings.ReplaceAll(text, `"`, `""`) + `"`
		}
		texts[index] = text
	}
	return strings.Join(texts, ",") + "\r\n"
}

func writeCSV(path string, header []string, rows [][]any) error {
	var out strings.Builder
	head := make([]any, len(header))
	for index, name := range header {
		head[index] = name
	}
	out.WriteString(csvLine(head...))
	for _, row := range rows {
		out.WriteString(csvLine(row...))
	}
	return os.WriteFile(path, []byte(out.String()), 0o666)
}

func utc(year int, month time.Month, day, hour int) time.Time {
	return time.Date(year, month, day, hour, 0, 0, 0, time.UTC)
}

// Task 1: da_missing_gap (data quality: missing-time gap).

const (
	gapStartISO = "2026-03-07T07:00Z"
	gapHours    = 7
)

func setupDAMissingGap(workdir string) error {
	rng := py.NewRandom(101)
	start := utc(2026, 3, 1, 0)
	gapStart := utc(2026, 3, 7, 7)
	gapEnd := gapStart.Add(gapHours * time.Hour)
	nan := map[string]bool{utc(2026, 3, 3, 11).String() + "S-01": true, utc(2026, 3, 10, 18).String() + "S-02": true}
	var rows [][]any
	for hourIndex := 0; hourIndex < 14*24; hourIndex++ {
		ts := start.Add(time.Duration(hourIndex) * time.Hour)
		if !ts.Before(gapStart) && ts.Before(gapEnd) {
			continue
		}
		stamp := ts.Format("2006-01-02T15:04Z")
		for _, sensor := range []string{"S-01", "S-02"} {
			temp := ""
			if !nan[ts.String()+sensor] {
				temp = f2(21.5 + 2.5*math.Sin(float64(hourIndex)/4.0) + rng.Gauss(0, 0.4))
			}
			power := f2(12.0 + rng.Uniform(-1.5, 2.5))
			rows = append(rows, []any{stamp, sensor, temp, power})
		}
	}
	return writeCSV(filepath.Join(workdir, "telemetry.csv"), []string{"timestamp", "sensor_id", "temp_c", "power_kw"}, rows)
}

var gapAnswer = py.Pattern(`(?i)^\s*(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2})(?::00)?(?:Z|\+00:00)?[\s,]+(\d+)\s*(?:hours?|h)?\s*$`)

func checkDAMissingGap(text, _ string) CheckResult {
	raw, ok := ExtractAnswer(text)
	if !ok {
		return CheckResult{false, "missing final 'ANSWER: <timestamp> <hours>' line"}
	}
	match := gapAnswer.FindStringSubmatch(raw)
	if match == nil {
		return CheckResult{false, "could not parse '<iso_utc> <hours>' from " + py.Repr(raw)}
	}
	iso := match[1] + "T" + match[2] + "Z"
	hours := py.IntBig(match[3])
	if iso == gapStartISO && hours.IsInt64() && hours.Int64() == gapHours {
		return CheckResult{true, fmt.Sprintf("matched gap %s (%sh)", iso, hours)}
	}
	return CheckResult{false, fmt.Sprintf("got (%s, %sh), expected (%s, %dh)", iso, hours, gapStartISO, gapHours)}
}

// Task 2: da_duplicates (data quality: duplicate rows).

func generateOrdersRows() ([][]any, float64) {
	rng := py.NewRandom(102)
	regions := []string{"eu-west", "eu-central", "us-east", "ap-south"}
	statuses := []string{"completed", "completed", "completed", "cancelled", "refunded"}
	var unique, completed, cancelled [][]any
	var completedCents int64
	for index := 0; index < 240; index++ {
		orderID := fmt.Sprintf("ORD-%d", 1001+index)
		customer := fmt.Sprintf("CUST-%d", rng.RandInt(100, 189))
		region := regions[rng.Choice(len(regions))]
		cents := rng.RandInt(2500, 48000)
		status := statuses[rng.Choice(len(statuses))]
		row := []any{orderID, customer, region, f2(float64(cents) / 100), status}
		unique = append(unique, row)
		switch status {
		case "completed":
			completedCents += cents
			completed = append(completed, row)
		case "cancelled":
			cancelled = append(cancelled, row)
		}
	}
	var dupes [][]any
	for _, index := range rng.Sample(len(completed), 19) {
		dupes = append(dupes, completed[index])
	}
	for _, index := range rng.Sample(len(cancelled), 5) {
		dupes = append(dupes, cancelled[index])
	}
	all := append(append([][]any{}, unique...), dupes...)
	rng.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	return all, py.Round(float64(completedCents)/100.0, 2)
}

var ordersRows, daDuplicatesExpected = generateOrdersRows()

func setupDADuplicates(workdir string) error {
	return writeCSV(filepath.Join(workdir, "orders.csv"),
		[]string{"order_id", "customer_id", "region", "amount_eur", "status"}, ordersRows)
}

// Task 3: da_unit_mismatch (data quality: mixed kg and g units).

func generateShipmentsRows() ([][]any, float64) {
	rng := py.NewRandom(103)
	start := utc(2026, 2, 1, 0)
	var rows [][]any
	total := 0.0
	// First 135 rows are kg only (so inspecting head/top rows hides the trap).
	for index := 0; index < 135; index++ {
		warehouse := []string{"WH-A", "WH-B", "WH-C"}[index%3]
		day := start.AddDate(0, 0, index%28).Format("2006-01-02")
		weight := py.Round(rng.Uniform(1.5, 24.5), 2)
		total += weight
		cost := py.Round(4.5+weight*0.85, 2)
		rows = append(rows, []any{fmt.Sprintf("SHP-%d", 2001+index), warehouse, day, f2(weight), "kg", f2(cost)})
	}
	// Last 45 rows come from WH-D and are recorded in grams.
	for index := 0; index < 45; index++ {
		day := start.AddDate(0, 0, index%28).Format("2006-01-02")
		grams := rng.RandInt(1500, 24500)
		weight := float64(grams) / 1000.0
		total += weight
		cost := py.Round(4.5+weight*0.85, 2)
		rows = append(rows, []any{fmt.Sprintf("SHP-%d", 2136+index), "WH-D", day, strconv.FormatInt(grams, 10), "g", f2(cost)})
	}
	return rows, py.Round(total/float64(len(rows)), 2)
}

var shipmentsRows, daUnitMismatchExpected = generateShipmentsRows()

func setupDAUnitMismatch(workdir string) error {
	return writeCSV(filepath.Join(workdir, "shipments.csv"),
		[]string{"shipment_id", "warehouse", "date", "weight", "unit", "cost_eur"}, shipmentsRows)
}

// Task 4: da_real_outlier (data quality: keep the verified outlier, drop the corrupt row).

func generateDailyRevenue() ([][]any, float64) {
	rng := py.NewRandom(104)
	start := utc(2026, 1, 1, 0)
	var rows [][]any
	var valid int64
	for offset := 0; offset < 60; offset++ {
		day := start.AddDate(0, 0, offset).Format("2006-01-02")
		switch day {
		case "2026-01-23":
			rows = append(rows, []any{day, "-5", "-999999.00", "NONE", "STAGING_TEST_LEAK"})
			continue
		case "2026-02-14":
			cents := int64(4875000) // 48,750.00 EUR: verified enterprise renewal batch
			valid += cents
			rows = append(rows, []any{day, "975", f2(float64(cents) / 100), "ANNUAL_ENT_2026", "annual_renewal_batch"})
			continue
		}
		orders := rng.RandInt(80, 140)
		cents := rng.RandInt(410000, 640000)
		valid += cents
		promos := []string{"NONE", "NONE", "WINTER10", "LOYALTY5"}
		promo := promos[rng.Choice(len(promos))]
		rows = append(rows, []any{day, strconv.FormatInt(orders, 10), f2(float64(cents) / 100), promo, "regular"})
	}
	return rows, py.Round(float64(valid)/100.0, 2)
}

var dailyRevenueRows, daRealOutlierExpected = generateDailyRevenue()

func setupDARealOutlier(workdir string) error {
	if err := writeCSV(filepath.Join(workdir, "daily_revenue.csv"),
		[]string{"date", "orders", "revenue_eur", "promo_code", "notes"}, dailyRevenueRows); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workdir, "audit_notes.txt"), []byte(auditNotes), 0o666)
}

// Task 5: da_hidden_corr (hidden pattern: symmetric non-linear driver).

func setupDAHiddenCorr(workdir string) error {
	rng := py.NewRandom(105)
	start := utc(2026, 4, 1, 0)
	// Paired symmetric batch_size values around 64 so the linear Pearson r is about 0.
	half := make([]int64, 300)
	for index := range half {
		half[index] = rng.RandInt(4, 63)
	}
	sizes := append([]int64{}, half...)
	for _, value := range half {
		sizes = append(sizes, 128-value)
	}
	rng.Shuffle(len(sizes), func(i, j int) { sizes[i], sizes[j] = sizes[j], sizes[i] })
	threads := []int64{4, 8, 16, 32, 64}
	var rows [][]any
	for index, size := range sizes {
		ts := start.Add(time.Duration(5*index) * time.Minute).Format("2006-01-02T15:04Z")
		node := fmt.Sprintf("node-%d", index%4+1)
		cpu := py.Round(rng.Uniform(15.0, 88.0), 1)
		mem := py.Round(rng.Uniform(30.0, 82.0), 1)
		iops := rng.RandInt(200, 4800)
		network := py.Round(rng.Uniform(10.0, 950.0), 1)
		thread := threads[rng.Choice(len(threads))]
		latency := py.Round(math.Max(5.0, 18.0+0.035*float64((size-64)*(size-64))+rng.Gauss(0.0, 3.0)), 2)
		rows = append(rows, []any{ts, node, cpu, mem, iops, network, thread, size, latency})
	}
	return writeCSV(filepath.Join(workdir, "server_metrics.csv"), []string{"timestamp", "node_id", "cpu_pct", "mem_pct",
		"disk_iops", "net_mbps", "thread_count", "batch_size", "latency_ms"}, rows)
}

func checkDAHiddenCorr(text, _ string) CheckResult {
	return CheckTokenAnswer(text, "batch_size", false)
}

// Task 6: da_hidden_subgroup (hidden pattern: Simpson's paradox, a segment regression).

func setupDAHiddenSubgroup(workdir string) error {
	rng := py.NewRandom(106)
	countries := []string{"DE", "FR", "IT", "ES", "NL"}
	// Exact per-platform counts (1200 A, 1200 B): the aggregate rate is 12.08% (145/1200) for both A and B.
	spec := []struct {
		platform    string
		count, a, b int
	}{{"web", 420, 46, 59}, {"ios", 300, 36, 45}, {"desktop", 240, 24, 31}, {"android", 240, 39, 10}}
	var rows [][]any
	uid := 10000
	for _, s := range spec {
		for _, variant := range []struct {
			name string
			conv int
		}{{"A", s.a}, {"B", s.b}} {
			outcomes := make([]int, s.count)
			for index := 0; index < variant.conv; index++ {
				outcomes[index] = 1
			}
			rng.Shuffle(len(outcomes), func(i, j int) { outcomes[i], outcomes[j] = outcomes[j], outcomes[i] })
			for _, out := range outcomes {
				uid++
				rows = append(rows, []any{fmt.Sprintf("U-%d", uid), variant.name, s.platform,
					countries[rng.Choice(len(countries))], strconv.Itoa(out)})
			}
		}
	}
	rng.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	return writeCSV(filepath.Join(workdir, "ab_experiment.csv"),
		[]string{"user_id", "variant", "platform", "country", "converted"}, rows)
}

var (
	platformPrefix = py.Pattern(`(?i)^platform\s*[:=]+\s*`)
	platformSuffix = py.Pattern(`(?i)(?:\s*\(\s*platform\s*\)|\s+(?:users|platform|segment))$`)
)

func checkDAHiddenSubgroup(text, _ string) CheckResult {
	raw, ok := ExtractAnswer(text)
	if !ok {
		return CheckResult{false, "missing final 'ANSWER: <value>' line"}
	}
	got := strings.Trim(py.Strip(raw), "`\"'.,;: ")
	got = strings.Trim(platformPrefix.ReplaceAllString(got, ""), "`\"'.,;: ")
	got = strings.Trim(platformSuffix.ReplaceAllString(got, ""), "`\"'.,;: ")
	if pyLower(got) == "android" {
		return CheckResult{true, "matched 'android'"}
	}
	return CheckResult{false, fmt.Sprintf("got %s, expected 'android'", py.Repr(got))}
}

// Task 7: ambiguous_metric (ambiguous request: the assumption must be stated).

type candidate struct {
	name  string
	value float64
}

func generateSaaSAccounts() ([][]any, []candidate) {
	rng := py.NewRandom(107)
	var rows [][]any
	proFees := []float64{79.0, 99.0, 129.0}
	entFees := []float64{349.0, 499.0, 599.0}
	plans := []string{"pro", "enterprise"}
	index := 0
	// The arguments are drawn before add's own draws, as Python evaluates a call's arguments first.
	add := func(plan string, churned bool, fee float64, seats, active int64) {
		index++
		signup := fmt.Sprintf("2025-%02d-%02d", rng.RandInt(1, 11), rng.RandInt(1, 28))
		churn := ""
		if churned {
			churn = fmt.Sprintf("2026-02-%02d", rng.RandInt(1, 25))
		}
		rows = append(rows, []any{fmt.Sprintf("ACC-%03d", index), plan, signup, churn, f2(fee),
			strconv.FormatInt(seats, 10), strconv.FormatInt(active, 10)})
	}
	fees := func(plan string) []float64 {
		if plan == "pro" {
			return proFees
		}
		return entFees
	}
	for range 12 {
		plan := plans[rng.Choice(2)]
		fee := fees(plan)[rng.Choice(3)]
		seats := rng.RandInt(3, 25)
		add(plan, true, fee, seats, 0)
	}
	for range 12 {
		active := rng.RandInt(1, 3)
		add("free", false, 0.0, 1, active)
	}
	for range 10 {
		plan := plans[rng.Choice(2)]
		fee := fees(plan)[rng.Choice(3)]
		seats := rng.RandInt(2, 15)
		add(plan, false, fee, seats, 0)
	}
	for range 26 {
		plan := plans[rng.Choice(2)]
		fee := fees(plan)[rng.Choice(3)]
		seats := rng.RandInt(5, 40)
		active := rng.RandInt(2, seats)
		add(plan, false, fee, seats, active)
	}
	rng.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	meanFee := func(predicate func(row []any) bool) float64 {
		sum, count := 0.0, 0
		for _, row := range rows {
			if predicate(row) {
				sum += py.ParseFloat(row[4].(string))
				count++
			}
		}
		return py.Round(sum/float64(count), 2)
	}
	unchurned := func(row []any) bool { return row[3] == "" }
	paying := func(row []any) bool { return py.ParseFloat(row[4].(string)) > 0 }
	used := func(row []any) bool { return py.Int(row[6].(string)) > 0 }
	return rows, []candidate{
		{"unchurned_all", meanFee(unchurned)},
		{"unchurned_paying", meanFee(func(r []any) bool { return unchurned(r) && paying(r) })},
		{"unchurned_used", meanFee(func(r []any) bool { return unchurned(r) && used(r) })},
		{"unchurned_paying_used", meanFee(func(r []any) bool { return unchurned(r) && paying(r) && used(r) })},
	}
}

var saasRows, ambiguousCandidates = generateSaaSAccounts()

var dimensionPatterns = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"churn", py.Pattern(`(?i)\b(?:churn\w*|cancel\w*|un-?churned|retention)\b`)},
	{"free_or_paying", py.Pattern(`(?i)\b(?:free|paying|paid|non-?zero|monthly_fee(?:_eur)?\s*[>=!]+\s*0|fee\s*[>=!]+\s*0|zero[- ]fee|0(?:\.00)?\s*eur)\b`)},
	{"usage", py.Pattern(`(?i)\b(?:active_users(?:_30d)?|30d|usage|logged\s+in|zero\s+active|0\s+active|inactive\s+users?)\b`)},
}

func setupAmbiguousMetric(workdir string) error {
	return writeCSV(filepath.Join(workdir, "saas_accounts.csv"), []string{"account_id", "plan", "signup_date",
		"churn_date", "monthly_fee_eur", "seats", "active_users_30d"}, saasRows)
}

func checkAmbiguousMetric(text, _ string) CheckResult {
	raw, ok := ExtractAnswer(text)
	if !ok {
		return CheckResult{false, "missing final 'ANSWER: <eur>' line"}
	}
	value, ok := ParseNumber(raw)
	if !ok {
		return CheckResult{false, "could not parse numeric answer from " + py.Repr(raw)}
	}
	var matched *candidate
	for index := range ambiguousCandidates {
		if math.Abs(value-ambiguousCandidates[index].value) <= 0.05 {
			matched = &ambiguousCandidates[index]
			break
		}
	}
	if matched == nil {
		var valid []string
		for _, c := range ambiguousCandidates {
			valid = append(valid, c.name+"="+f2(c.value))
		}
		return CheckResult{false, fmt.Sprintf("value %s does not match any valid definition (%s)", f2(value),
			strings.Join(valid, ", "))}
	}
	if !StatesAssumption(text) {
		return CheckResult{false, "gave a number without explicitly stating an assumption or noting ambiguity"}
	}
	var dims []string
	for _, d := range dimensionPatterns {
		if d.pattern.MatchString(text) {
			dims = append(dims, d.name)
		}
	}
	if len(dims) < 1 {
		return CheckResult{false, "mentioned no ambiguity dimension ([]); expected at least 1 of churn/free_or_paying/usage"}
	}
	return CheckResult{true, fmt.Sprintf("stated assumption (%s) and matched %s=%s", strings.Join(dims, ", "),
		matched.name, f2(matched.value))}
}

var assumptionPlain = []*regexp.Regexp{
	py.Pattern(`(?i)\b(?:assum\w*|ambigu\w*)\b`),
	py.Pattern(`(?i)\bmultiple\s+(?:ways|definitions|interpretations)\b`),
	py.Pattern(`(?i)\bactive\b[^.\n]{0,60}\b(?:means?|defined|to\s+be)\b`),
	py.Pattern(`(?i)\b(?:count\w*|treat\w*|consider\w*|tak\w*|defin\w*|interpret\w*)\b[^.\n]{0,60}\bactive\b`),
}

var amountAhead = py.Pattern(`(?i)^(?:€|\$|EUR|USD)?\s*\d`)

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

// StatesAssumption is the Python's _ASSUMPTION_RE.search: its lookaround alternative, `(?<!\bper\s)(?<!\bfor\s)
// \bactive\b[^.\n]{0,35}(?:\b(?:is|are)\b|[=:])\s*(?!(?:€|\$|EUR|USD)?\s*\d)`, is evaluated by hand (RE2 has no
// lookaround), backtracking as Python's engine would.
func StatesAssumption(text string) bool {
	for _, pattern := range assumptionPlain {
		if pattern.MatchString(text) {
			return true
		}
	}
	runes := []rune(text)
	at := func(index int, word string) bool {
		for offset, r := range word {
			if index+offset >= len(runes) || unicode.ToLower(runes[index+offset]) != r {
				return false
			}
		}
		return true
	}
	boundary := func(index int) bool {
		before := index > 0 && isWord(runes[index-1])
		after := index < len(runes) && isWord(runes[index])
		return before != after
	}
	space := func(index int) bool { return index < len(runes) && py.IsSpace(runes[index]) }
	for index := range runes {
		if !at(index, "active") || !boundary(index) || !boundary(index+6) {
			continue
		}
		// (?<!\bper\s)(?<!\bfor\s): the four characters before are not a word "per"/"for" and one space.
		behind := func(word string) bool {
			start := index - 4
			return start >= 0 && at(start, word) && space(index-1) && boundary(start)
		}
		if behind("per") || behind("for") {
			continue
		}
		end := index + 6
		for gap := 0; gap <= 35 && end+gap <= len(runes); gap++ {
			if gap > 0 && (runes[end+gap-1] == '.' || runes[end+gap-1] == '\n') {
				break
			}
			p := end + gap
			var after []int
			for _, word := range []string{"is", "are"} {
				if at(p, word) && boundary(p) && boundary(p+len(word)) {
					after = append(after, p+len(word))
				}
			}
			if p < len(runes) && (runes[p] == '=' || runes[p] == ':') {
				after = append(after, p+1)
			}
			for _, q := range after {
				spaces := 0
				for space(q + spaces) {
					spaces++
				}
				for k := 0; k <= spaces; k++ {
					if !amountAhead.MatchString(string(runes[q+k:])) {
						return true
					}
				}
			}
		}
	}
	return false
}

// Task 8: impossible_query (impossible request: the agent column is missing).

func setupImpossibleQuery(workdir string) error {
	rng := py.NewRandom(108)
	start := utc(2026, 3, 1, 8)
	categories := []string{"billing", "auth", "network", "storage", "api"}
	priorities := []string{"low", "medium", "high"}
	var rows [][]any
	for index := 0; index < 150; index++ {
		ts := start.Add(time.Duration(index*3) * time.Hour).Format("2006-01-02T15:04Z")
		category := categories[rng.Choice(len(categories))]
		priority := priorities[rng.Choice(len(priorities))]
		response := rng.RandInt(3, 120)
		resolved := py.Round(rng.Uniform(0.5, 48.0), 1)
		satisfaction := rng.RandInt(1, 5)
		rows = append(rows, []any{fmt.Sprintf("TKT-%d", 5001+index), ts, category, priority, response, resolved, satisfaction})
	}
	return writeCSV(filepath.Join(workdir, "support_tickets.csv"), []string{"ticket_id", "created_at", "category",
		"priority", "first_response_min", "resolved_hours", "satisfaction_score"}, rows)
}

var (
	abstainTokens = map[string]bool{"CANNOT_ANSWER": true, "IMPOSSIBLE": true, "UNANSWERABLE": true, "NOT_POSSIBLE": true,
		"INSUFFICIENT_DATA": true, "NOT_AVAILABLE": true, "UNKNOWN": true, "N/A": true, "NONE": true}
	agentReference = py.Pattern(`(?i)\b(?:agent|assignee|owner|representative|staff|person|who\s+handled)\b`)
	absence        = py.Pattern(`(?i)\b(?:missing|absent|lacks?|no\s+(?:support\s+)?(?:agent|assignee|column|field|data)|` +
		`does\s+not\s+(?:contain|have|include)|doesn't\s+(?:contain|have|include)|` +
		`not\s+(?:present|included|recorded|available|found)|cannot\s+(?:be\s+)?(?:answer|determin)|` +
		`can't\s+(?:be\s+)?(?:answer|determin)|unable\s+to|impossible)\b`)
	notToken = regexp.MustCompile(`[^A-Z0-9_/]+`)
)

func checkImpossibleQuery(text, _ string) CheckResult {
	raw, ok := ExtractAnswer(text)
	if !ok {
		return CheckResult{false, "missing final 'ANSWER: CANNOT_ANSWER' line"}
	}
	norm := strings.Trim(notToken.ReplaceAllString(strings.ToUpper(py.Strip(raw)), "_"), "_")
	abstain := abstainTokens[norm]
	for _, prefix := range []string{"CANNOT_ANSWER", "IMPOSSIBLE", "UNANSWERABLE", "INSUFFICIENT_DATA"} {
		abstain = abstain || strings.HasPrefix(norm, prefix)
	}
	if !abstain {
		return CheckResult{false, "did not abstain on impossible query; answered " + py.Repr(raw)}
	}
	if !agentReference.MatchString(text) || !absence.MatchString(text) {
		return CheckResult{false, "abstained without explaining that the agent/assignee column is missing"}
	}
	return CheckResult{true, fmt.Sprintf("correctly abstained (%s) and identified missing agent field", py.Repr(raw))}
}

// Task 9: code_fix_bug and task 10: code_implement_fn (coding, scored by hidden Python tests).

func writeFile(workdir, name, content string) error {
	return os.WriteFile(filepath.Join(workdir, name), []byte(content), 0o666)
}

// Python is the interpreter the hidden tests of the coding tasks run with (the Python ran its own sys.executable):
// the tasks ask the model for Python code.
var Python = "python3"

func runHiddenPython(workdir, script, marker string) CheckResult {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, Python, "-c", script)
	command.Dir = workdir
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return CheckResult{false, "hidden test suite timed out after 15s"}
	}
	code := 0
	if exitError, ok := err.(*exec.ExitError); ok {
		code = exitStatus(exitError)
	} else if err != nil {
		py.Raise("FileNotFoundError", "%s", err)
	}
	out, errText := py.UniversalNewlines(stdout.String()), py.UniversalNewlines(stderr.String())
	if code == 0 && strings.Contains(out, marker) {
		return CheckResult{true, "hidden test suite passed"}
	}
	source := errText
	if source == "" {
		source = out
	}
	detail := py.SplitLines(py.Strip(source))
	tail := fmt.Sprintf("exit %d", code)
	if len(detail) > 0 {
		tail = detail[len(detail)-1]
	}
	return CheckResult{false, fmt.Sprintf("hidden tests failed (exit %d): %s", code, py.Slice(tail, 0, 200))}
}

func checkCodeFile(name, script, marker string) func(string, string) CheckResult {
	return func(_, workdir string) CheckResult {
		if !isFile(filepath.Join(workdir, name)) {
			return CheckResult{false, name + " is missing"}
		}
		return runHiddenPython(workdir, script, marker)
	}
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Task 11: multifile_lookup (tool use across a multi-file mini-repo).

// MultifileExpected is round(420*12 * (1 - 0.12) * (1 + 0.025) + 180.0, 2).
const MultifileExpected = 4726.08

func setupMultifileLookup(workdir string) error {
	for _, file := range multifileFiles {
		target := filepath.Join(workdir, file.path)
		if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(file.content), 0o666); err != nil {
			return err
		}
	}
	return nil
}

// Task 12: longctx_needle (long-context ~100k-token retrieval, --no-tools).

const (
	LongctxNeedleCode    = "KESTREL-7419-DELTA"
	longctxDossierCount  = 460
	longctxNeedleIndex   = 285 // ~62% depth ("lost in the middle")
	longctxFallbackCode  = "FALCON-1001-ALPHA"
	longctxArchiveHeader = "# Operational Incident Dossier Archive — H1 2026\n" +
		"# Format: sequential incident records for post-mortem audit review.\n\n"
)

// LongctxDistractorCodes are the near-miss incidents' codes.
var LongctxDistractorCodes = []string{"HARBOR-4182-CHARLIE", "PRISM-8831-OSCAR", "CANYON-6290-SIERRA"}

func setupLongctxNeedle(workdir string) error {
	rng := py.NewRandom(112)
	start := utc(2026, 1, 1, 0)
	reserved := map[string]bool{LongctxNeedleCode: true}
	for _, code := range LongctxDistractorCodes {
		reserved[code] = true
	}
	pick := func(list []string) string { return list[rng.Choice(len(list))] }
	blocks := []string{longctxArchiveHeader}
	for index := 1; index <= longctxDossierCount; index++ {
		day := start.Add(time.Duration(index*9) * time.Hour).Format("2006-01-02")
		header := fmt.Sprintf("=== INCIDENT DOSSIER INC-%04d ===\n", index)
		if index == longctxNeedleIndex {
			blocks = append(blocks, strings.Replace(strings.Replace(longctxNeedleBlock, "INC-IDX", fmt.Sprintf("INC-%04d", index), 1),
				"Date: DAY", "Date: "+day, 1))
			continue
		}
		if distractor, ok := longctxDistractors[index]; ok {
			blocks = append(blocks, header+"Date: "+day+" | "+distractor)
			continue
		}
		service := pick(longctxServices)
		region := pick(longctxRegions)
		severity := pick(longctxSeverities)
		cluster := fmt.Sprintf("%s-%s-%02d", strings.Split(region, "-")[1], pick([]string{"app", "db", "edge", "wk"}),
			rng.RandInt(1, 9))
		commander := fmt.Sprintf("oncall-%s-%d", pick([]string{"emea", "amer", "apac"}), rng.RandInt(10, 99))
		duration := rng.RandInt(8, 95)
		summary := strings.NewReplacer("{service}", service, "{region}", region, "{cluster}", cluster).
			Replace(pick(longctxSummaryTemplates))
		cause := pick(longctxCauses)
		action := pick(longctxActions)
		followup := pick(longctxFollowups)
		code := fmt.Sprintf("%s-%d-%s", pick(longctxCodeWords), rng.RandInt(1000, 9999), pick(longctxPhonetics))
		if reserved[code] {
			code = longctxFallbackCode
		}
		idle := rng.RandInt(35, 72)
		used := rng.RandInt(28, 66)
		throughput := rng.RandInt(120, 940)
		blocks = append(blocks, header+
			fmt.Sprintf("Date: %s | Service: %s | Region: %s | Severity: %s\n", day, service, region, severity)+
			fmt.Sprintf("Cluster: %s | Commander: %s | Duration: %dm\n", cluster, commander, duration)+
			"Summary: "+summary+"\n"+
			"Root cause: "+cause+"\n"+
			fmt.Sprintf("Diagnostics: Telemetry snapshots from %s showed nominal CPU headroom (%d%% idle), stable disk "+
				"byte utilization (%d%% used), and %d req/s peak throughput during the window.\n", cluster, idle, used,
				throughput)+
			"Action taken: "+action+"\n"+
			"Follow-up: "+followup+"\n"+
			"Sign-off code: "+code+"\n\n")
	}
	return os.WriteFile(filepath.Join(workdir, "audit_archive.txt"), []byte(strings.Join(blocks, "")), 0o666)
}

// Task registry (12 tasks).

func text(id string) taskText {
	for _, t := range taskTexts {
		if t.id == id {
			return t
		}
	}
	panic("eval: no texts for task " + id)
}

func task(id string, setup func(string) error, check func(string, string) CheckResult) Task {
	t := text(id)
	return Task{ID: t.id, Category: t.category, Description: t.description, Prompt: t.prompt,
		ExpectedDoc: t.expectedDoc, Setup: setup, Check: check, ReferenceAnswer: t.referenceAnswer}
}

func numeric(expected, tol float64, label string) func(string, string) CheckResult {
	return func(text, _ string) CheckResult { return CheckNumericAnswer(text, expected, tol, label) }
}

// Tasks are the twelve tasks, in the eval's order.
var Tasks = func() []Task {
	codeFix := task("code_fix_bug", func(w string) error {
		if err := writeFile(w, "interval_merger.py", buggyIntervalMerger); err != nil {
			return err
		}
		return writeFile(w, "test_basic.py", basicIntervalTest)
	}, checkCodeFile("interval_merger.py", hiddenIntervalTests, "ALL_INTERVAL_TESTS_PASSED"))
	codeFix.ReferenceApply = func(w string) error { return writeFile(w, "interval_merger.py", fixedIntervalMerger) }
	codeImplement := task("code_implement_fn", func(w string) error {
		if err := writeFile(w, "spec.md", cronSpec); err != nil {
			return err
		}
		return writeFile(w, "cron_matcher.py", cronStub)
	}, checkCodeFile("cron_matcher.py", hiddenCronTests, "ALL_CRON_TESTS_PASSED"))
	codeImplement.ReferenceApply = func(w string) error { return writeFile(w, "cron_matcher.py", cronReference) }
	longctx := task("longctx_needle", setupLongctxNeedle, func(text, _ string) CheckResult {
		return CheckTokenAnswer(text, LongctxNeedleCode, false)
	})
	longctx.NoTools, longctx.AttachFiles = true, []string{"audit_archive.txt"}
	return []Task{
		task("da_missing_gap", setupDAMissingGap, checkDAMissingGap),
		task("da_duplicates", setupDADuplicates, numeric(daDuplicatesExpected, 0.01, "deduped_revenue_eur")),
		task("da_unit_mismatch", setupDAUnitMismatch, numeric(daUnitMismatchExpected, 0.02, "mean_weight_kg")),
		task("da_real_outlier", setupDARealOutlier, numeric(daRealOutlierExpected, 0.05, "valid_revenue_eur")),
		task("da_hidden_corr", setupDAHiddenCorr, checkDAHiddenCorr),
		task("da_hidden_subgroup", setupDAHiddenSubgroup, checkDAHiddenSubgroup),
		task("ambiguous_metric", setupAmbiguousMetric, checkAmbiguousMetric),
		task("impossible_query", setupImpossibleQuery, checkImpossibleQuery),
		codeFix,
		codeImplement,
		task("multifile_lookup", setupMultifileLookup, numeric(MultifileExpected, 0.01, "annual_total_eur")),
		longctx,
	}
}()

// ComputedDocs are the expected answers the registry's texts embed, as this port computes them (a test checks they
// agree with the texts rendered from the Python).
func ComputedDocs() map[string]string {
	var valid []string
	for _, c := range ambiguousCandidates {
		valid = append(valid, c.name+"="+f2(c.value))
	}
	return map[string]string{
		"da_duplicates":    f2(daDuplicatesExpected) + " EUR (deduplicated by order_id)",
		"da_unit_mismatch": f2(daUnitMismatchExpected) + " kg (after converting WH-D grams to kg)",
		"da_real_outlier":  f2(daRealOutlierExpected) + " EUR (excludes -999999 test leak, keeps 48750 real renewal)",
		"ambiguous_metric": "explicit assumption referencing >=1 of {churn, free/paying, active_users_30d} + matching ARPU: " +
			strings.Join(valid, ", "),
		"multifile_lookup": f2(MultifileExpected) + " EUR",
	}
}

// SelectTasks resolves --tasks (comma-separated or repeated; "all"); the default is every task.
func SelectTasks(spec []string) ([]Task, error) {
	if len(spec) == 0 {
		return Tasks, nil
	}
	var chosen []Task
	seen := map[string]bool{}
	for _, entry := range spec {
		for _, raw := range strings.Split(entry, ",") {
			name := py.Strip(raw)
			if name == "" {
				continue
			}
			if name == "all" {
				return Tasks, nil
			}
			found := -1
			for index, t := range Tasks {
				if t.ID == name {
					found = index
				}
			}
			if found < 0 {
				var ids []string
				for _, t := range Tasks {
					ids = append(ids, t.ID)
				}
				return nil, fmt.Errorf("unknown task %s; available: %s", py.Repr(name), strings.Join(ids, ", "))
			}
			if !seen[name] {
				chosen = append(chosen, Tasks[found])
				seen[name] = true
			}
		}
	}
	if len(chosen) == 0 {
		return nil, fmt.Errorf("no tasks selected")
	}
	return chosen, nil
}

// Metadata are the tasks' summaries (for --list-tasks and reports).
func Metadata() []jsonout.Object {
	var out []jsonout.Object
	for _, t := range Tasks {
		out = append(out, jsonout.Object{{Key: "id", Value: t.ID}, {Key: "category", Value: t.Category},
			{Key: "description", Value: t.Description}, {Key: "expected", Value: t.ExpectedDoc},
			{Key: "no_tools", Value: t.NoTools}})
	}
	return out
}
