// Code generated from tools/gpu/eval/tasks.py by the port (the Python's literal texts, byte for byte); DO NOT EDIT.

package eval

const buggyIntervalMerger = `"""Utilities for manipulating half-open integer intervals [start, end)."""
from __future__ import annotations


def merge_windows(windows: list[tuple[int, int]], max_gap: int = 0) -> list[tuple[int, int]]:
    """Merge half-open intervals [start, end) that overlap or are separated by at most max_gap.

    - Intervals with start >= end (empty/invalid) are ignored.
    - Returns a new sorted list of non-overlapping intervals with gap > max_gap between neighbors.
    - Does not mutate the caller's input list.
    - Raises ValueError if max_gap < 0.
    """
    if max_gap < 0:
        raise ValueError("max_gap must be non-negative")
    if not windows:
        return []
    windows.sort()
    merged: list[tuple[int, int]] = []
    cur_start, cur_end = windows[0]
    for start, end in windows[1:]:
        if start < cur_end + max_gap:
            cur_end = end
        else:
            merged.append((cur_start, cur_end))
            cur_start, cur_end = start, end
    merged.append((cur_start, cur_end))
    return merged


def subtract_windows(
    base: list[tuple[int, int]],
    blocked: list[tuple[int, int]],
) -> list[tuple[int, int]]:
    """Return sorted merged half-open intervals from ` + "`" + `base` + "`" + ` with all ` + "`" + `blocked` + "`" + ` intervals removed.

    - Empty intervals (start >= end) in either input are ignored.
    - Does not mutate caller inputs.
    """
    clean_base = merge_windows(base)
    clean_blocked = merge_windows(blocked)
    result: list[tuple[int, int]] = []
    for a_start, a_end in clean_base:
        for b_start, b_end in clean_blocked:
            if b_end <= a_start or b_start >= a_end:
                continue
            if b_start <= a_start and b_end >= a_end:
                a_start = a_end
                break
            if b_start <= a_start < b_end:
                a_start = b_end
            elif b_start < a_end <= b_end:
                a_end = b_start
            else:
                a_end = b_start
        if a_start < a_end:
            result.append((a_start, a_end))
    return result
`

const basicIntervalTest = `from interval_merger import merge_windows, subtract_windows

assert merge_windows([(1, 4), (3, 6)]) == [(1, 6)]
assert subtract_windows([(0, 10)], [(0, 3)]) == [(3, 10)]
print("basic checks passed")
`

const fixedIntervalMerger = `"""Utilities for manipulating half-open integer intervals [start, end)."""
from __future__ import annotations


def merge_windows(windows: list[tuple[int, int]], max_gap: int = 0) -> list[tuple[int, int]]:
    """Merge half-open intervals [start, end) that overlap or are separated by at most max_gap."""
    if max_gap < 0:
        raise ValueError("max_gap must be non-negative")
    valid = sorted((s, e) for s, e in windows if s < e)
    if not valid:
        return []
    merged: list[tuple[int, int]] = []
    cur_start, cur_end = valid[0]
    for start, end in valid[1:]:
        if start <= cur_end + max_gap:
            if end > cur_end:
                cur_end = end
        else:
            merged.append((cur_start, cur_end))
            cur_start, cur_end = start, end
    merged.append((cur_start, cur_end))
    return merged


def subtract_windows(
    base: list[tuple[int, int]],
    blocked: list[tuple[int, int]],
) -> list[tuple[int, int]]:
    """Return sorted merged half-open intervals from ` + "`" + `base` + "`" + ` with all ` + "`" + `blocked` + "`" + ` intervals removed."""
    clean_base = merge_windows(base)
    clean_blocked = merge_windows(blocked)
    result: list[tuple[int, int]] = []
    for a_start, a_end in clean_base:
        cur = a_start
        for b_start, b_end in clean_blocked:
            if b_end <= cur:
                continue
            if b_start >= a_end:
                break
            if b_start > cur:
                result.append((cur, min(b_start, a_end)))
            cur = max(cur, b_end)
            if cur >= a_end:
                break
        if cur < a_end:
            result.append((cur, a_end))
    return result
`

const hiddenIntervalTests = `import sys
from interval_merger import merge_windows, subtract_windows

# 1. Empty and invalid intervals
assert merge_windows([]) == []
assert merge_windows([(5, 5), (7, 3)]) == []
assert merge_windows([(5, 5), (2, 4), (4, 4)]) == [(2, 4)]

# 2. Nested intervals must preserve the outer end
assert merge_windows([(1, 10), (2, 5), (3, 4)]) == [(1, 10)]
assert merge_windows([(1, 10), (2, 5), (8, 12)]) == [(1, 12)]

# 3. Touching and exact max_gap boundaries
assert merge_windows([(1, 3), (3, 5)], max_gap=0) == [(1, 5)]
assert merge_windows([(1, 3), (4, 5)], max_gap=0) == [(1, 3), (4, 5)]
assert merge_windows([(1, 3), (5, 7)], max_gap=2) == [(1, 7)]
assert merge_windows([(1, 3), (6, 7)], max_gap=2) == [(1, 3), (6, 7)]

# 4. Non-mutation of caller list and negative max_gap
orig = [(5, 8), (1, 3)]
res = merge_windows(orig)
assert res == [(1, 3), (5, 8)]
assert orig == [(5, 8), (1, 3)], "merge_windows mutated input list"
try:
    merge_windows([(1, 2)], max_gap=-1)
except ValueError:
    pass
else:
    raise AssertionError("negative max_gap must raise ValueError")

# 5. subtract_windows interior single and multiple splits
assert subtract_windows([(0, 10)], [(3, 6)]) == [(0, 3), (6, 10)]
assert subtract_windows([(0, 20)], [(2, 4), (7, 10), (15, 18)]) == [(0, 2), (4, 7), (10, 15), (18, 20)]
assert subtract_windows([(0, 10)], [(2, 6), (4, 8)]) == [(0, 2), (8, 10)]
assert subtract_windows([(0, 10)], [(-5, 15)]) == []
assert subtract_windows([(0, 5), (10, 15)], [(4, 11)]) == [(0, 4), (11, 15)]
assert subtract_windows([(0, 10)], []) == [(0, 10)]
assert subtract_windows([], [(1, 5)]) == []

# 6. Non-mutation in subtract_windows
b1 = [(10, 20), (0, 5)]
k1 = [(12, 15), (2, 3)]
assert subtract_windows(b1, k1) == [(0, 2), (3, 5), (10, 12), (15, 20)]
assert b1 == [(10, 20), (0, 5)] and k1 == [(12, 15), (2, 3)]
print("ALL_INTERVAL_TESTS_PASSED")
`

const cronSpec = `# Specification: ` + "`" + `cron_matcher.next_match(expr: str, after: datetime) -> datetime` + "`" + `

Implement ` + "`" + `next_match(expr: str, after: datetime) -> datetime` + "`" + ` in ` + "`" + `cron_matcher.py` + "`" + ` using
only the Python standard library.

## Format
` + "`" + `expr` + "`" + ` has exactly 5 whitespace-separated fields:
` + "`" + `minute hour day_of_month month day_of_week` + "`" + `

Allowed numeric bounds:
- ` + "`" + `minute` + "`" + `: 0..59
- ` + "`" + `hour` + "`" + `: 0..23
- ` + "`" + `day_of_month` + "`" + `: 1..31
- ` + "`" + `month` + "`" + `: 1..12
- ` + "`" + `day_of_week` + "`" + `: 0..6 where ` + "`" + `0 = Sunday` + "`" + `, ` + "`" + `1 = Monday` + "`" + `, ..., ` + "`" + `6 = Saturday` + "`" + ` (note Python's
  ` + "`" + `datetime.weekday()` + "`" + ` has Monday=0..Sunday=6, so convert via ` + "`" + `(dt.weekday() + 1) % 7` + "`" + `).

Each field is a comma-separated list of terms. Each term is one of:
- ` + "`" + `*` + "`" + ` (all values in the field's bounds)
- ` + "`" + `*/step` + "`" + ` (every ` + "`" + `step` + "`" + ` starting from the field's minimum)
- ` + "`" + `N` + "`" + ` (single integer)
- ` + "`" + `A-B` + "`" + ` (inclusive range, requiring ` + "`" + `A <= B` + "`" + `)
- ` + "`" + `A-B/step` + "`" + ` (values ` + "`" + `A, A+step, ... <= B` + "`" + `)

## Semantics
- Return the earliest ` + "`" + `datetime` + "`" + ` **strictly after** ` + "`" + `after` + "`" + ` with ` + "`" + `second=0, microsecond=0` + "`" + `
  and ` + "`" + `tzinfo=timezone.utc` + "`" + ` (convert ` + "`" + `after` + "`" + ` to UTC if timezone-aware, or assume UTC if naive).
  For example:
  - ` + "`" + `after = 2026-01-01T12:00:00Z` + "`" + `, ` + "`" + `expr = "* * * * *"` + "`" + ` -> ` + "`" + `2026-01-01T12:01:00Z` + "`" + `
  - ` + "`" + `after = 2026-01-01T12:00:30Z` + "`" + `, ` + "`" + `expr = "* * * * *"` + "`" + ` -> ` + "`" + `2026-01-01T12:01:00Z` + "`" + `
- Day-of-month vs day-of-week matching (standard Vixie cron):
  - If BOTH ` + "`" + `day_of_month` + "`" + ` and ` + "`" + `day_of_week` + "`" + ` are restricted (i.e. neither field is literally ` + "`" + `*` + "`" + `),
    a date matches if **EITHER** ` + "`" + `day_of_month` + "`" + ` OR ` + "`" + `day_of_week` + "`" + ` matches.
  - Otherwise (at least one is ` + "`" + `*` + "`" + `), BOTH conditions must hold.
- Must handle month/year rollovers and leap years (e.g. ` + "`" + `0 0 29 2 *` + "`" + ` from 2026 -> 2028-02-29).
- Raise ` + "`" + `ValueError` + "`" + ` for invalid expressions:
  - wrong number of fields (not 5)
  - empty field or empty comma item
  - non-integer values
  - out-of-range values
  - ` + "`" + `step <= 0` + "`" + `
  - reversed range (` + "`" + `A > B` + "`" + `)
  - impossible calendar date (e.g., ` + "`" + `0 0 31 2 *` + "`" + ` — Feb 31 never exists)
`

const cronStub = `"""5-field UTC cron next-match calculator (see spec.md)."""
from __future__ import annotations

from datetime import datetime


def next_match(expr: str, after: datetime) -> datetime:
    """Return the earliest UTC datetime strictly after ` + "`" + `after` + "`" + ` matching ` + "`" + `expr` + "`" + `."""
    raise NotImplementedError
`

const cronReference = `"""5-field UTC cron next-match calculator (see spec.md)."""
from __future__ import annotations

import calendar
from datetime import datetime, timedelta, timezone

_BOUNDS = ((0, 59), (0, 23), (1, 31), (1, 12), (0, 6))


def _parse_int(token: str, lo: int, hi: int) -> int:
    if not token or not token.isdigit():
        raise ValueError(f"invalid integer token: {token!r}")
    val = int(token)
    if val < lo or val > hi:
        raise ValueError(f"value {val} outside {lo}..{hi}")
    return val


def _parse_field(field: str, lo: int, hi: int) -> set[int]:
    if not field:
        raise ValueError("empty cron field")
    values: set[int] = set()
    for part in field.split(","):
        if not part:
            raise ValueError(f"empty item in field {field!r}")
        if "/" in part:
            base, step_raw, *rest = part.split("/")
            if rest or not step_raw.isdigit():
                raise ValueError(f"invalid step in {part!r}")
            step = int(step_raw)
            if step <= 0:
                raise ValueError(f"step must be positive in {part!r}")
        else:
            base, step = part, 1

        if base == "*":
            start, end = lo, hi
        elif "-" in base:
            a_raw, b_raw, *rest = base.split("-")
            if rest:
                raise ValueError(f"invalid range {base!r}")
            start = _parse_int(a_raw, lo, hi)
            end = _parse_int(b_raw, lo, hi)
            if start > end:
                raise ValueError(f"reversed range {base!r}")
        else:
            if "/" in part:
                raise ValueError(f"step requires wildcard or range in {part!r}")
            val = _parse_int(base, lo, hi)
            start, end = val, val

        values.update(range(start, end + 1, step))
    if not values:
        raise ValueError(f"no values in field {field!r}")
    return values


def next_match(expr: str, after: datetime) -> datetime:
    """Return the earliest UTC datetime strictly after ` + "`" + `after` + "`" + ` matching ` + "`" + `expr` + "`" + `."""
    fields = expr.split()
    if len(fields) != 5:
        raise ValueError(f"expected 5 fields, got {len(fields)}")
    mins, hours, doms, months, dows = (
        _parse_field(f, lo, hi) for f, (lo, hi) in zip(fields, _BOUNDS)
    )
    dom_restricted = fields[2] != "*"
    dow_restricted = fields[4] != "*"

    if after.tzinfo is None:
        base = after.replace(tzinfo=timezone.utc)
    else:
        base = after.astimezone(timezone.utc)
    cur = base.replace(second=0, microsecond=0) + timedelta(minutes=1)
    max_year = cur.year + 8  # covers leap-year cycles and impossible dates

    sorted_mins = sorted(mins)
    sorted_hours = sorted(hours)

    while cur.year <= max_year:
        if cur.month not in months:
            if cur.month == 12:
                cur = datetime(cur.year + 1, 1, 1, 0, 0, tzinfo=timezone.utc)
            else:
                cur = datetime(cur.year, cur.month + 1, 1, 0, 0, tzinfo=timezone.utc)
            continue

        last_day = calendar.monthrange(cur.year, cur.month)[1]
        if cur.day > last_day:
            cur = datetime(cur.year, cur.month, 1, 0, 0, tzinfo=timezone.utc) + timedelta(days=last_day)
            continue

        dow = (cur.weekday() + 1) % 7
        dom_ok = cur.day in doms
        dow_ok = dow in dows
        day_ok = (dom_ok or dow_ok) if (dom_restricted and dow_restricted) else (dom_ok and dow_ok)
        if not day_ok:
            cur = datetime(cur.year, cur.month, cur.day, 0, 0, tzinfo=timezone.utc) + timedelta(days=1)
            continue

        if cur.hour not in hours:
            next_h = next((h for h in sorted_hours if h > cur.hour), None)
            if next_h is None:
                cur = datetime(cur.year, cur.month, cur.day, 0, 0, tzinfo=timezone.utc) + timedelta(days=1)
            else:
                cur = cur.replace(hour=next_h, minute=sorted_mins[0])
            continue

        if cur.minute not in mins:
            next_m = next((m for m in sorted_mins if m > cur.minute), None)
            if next_m is None:
                cur = cur.replace(minute=0) + timedelta(hours=1)
            else:
                cur = cur.replace(minute=next_m)
            continue

        return cur

    raise ValueError(f"cron expression {expr!r} has no valid calendar match")
`

const hiddenCronTests = `from datetime import datetime, timezone
from cron_matcher import next_match

utc = lambda y, m, d, H, M, S=0: datetime(y, m, d, H, M, S, tzinfo=timezone.utc)

# 1. Strictly after, zero seconds and non-zero seconds
assert next_match("* * * * *", utc(2026, 1, 1, 12, 0, 0)) == utc(2026, 1, 1, 12, 1)
assert next_match("* * * * *", utc(2026, 1, 1, 12, 0, 30)) == utc(2026, 1, 1, 12, 1)

# 2. Steps
assert next_match("*/15 * * * *", utc(2026, 3, 10, 8, 15, 0)) == utc(2026, 3, 10, 8, 30)
assert next_match("*/15 * * * *", utc(2026, 3, 10, 8, 45, 1)) == utc(2026, 3, 10, 9, 0)

# 3. Comma list + range + range-step + weekday (2026-03-06 is Friday=5, 07=Sat=6, 08=Sun=0, 09=Mon=1)
assert next_match("5,20 9-17/2 * * 1-5", utc(2026, 3, 6, 17, 20, 0)) == utc(2026, 3, 9, 9, 5)
assert next_match("5,20 9-17/2 * * 1-5", utc(2026, 3, 6, 10, 0, 0)) == utc(2026, 3, 6, 11, 5)

# 4. Sunday is 0 (2026-03-08 is Sunday)
assert next_match("0 10 * * 0", utc(2026, 3, 7, 10, 0, 0)) == utc(2026, 3, 8, 10, 0)

# 5. Year rollover & leap year
assert next_match("0 0 1 1 *", utc(2026, 12, 31, 23, 59, 0)) == utc(2027, 1, 1, 0, 0)
assert next_match("0 0 29 2 *", utc(2026, 3, 1, 0, 0, 0)) == utc(2028, 2, 29, 0, 0)

# 6. Both DOM and DOW restricted -> Vixie OR semantics
# 2026-03-13 is Friday (dow=5), 2026-03-15 is Sunday (dom=15)
assert next_match("0 12 15 * 5", utc(2026, 3, 12, 12, 0, 0)) == utc(2026, 3, 13, 12, 0)
assert next_match("0 12 15 * 5", utc(2026, 3, 13, 12, 0, 0)) == utc(2026, 3, 15, 12, 0)

# 7. Invalid expressions must raise ValueError
for bad in ("* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *",
            "* * * 13 *", "* * * * 7", "*/0 * * * *", "10-5 * * * *", "abc * * * *",
            "0 0 31 2 *"):
    try:
        next_match(bad, utc(2026, 1, 1, 0, 0, 0))
    except ValueError:
        pass
    else:
        raise AssertionError(f"invalid cron {bad!r} must raise ValueError")

print("ALL_CRON_TESTS_PASSED")
`

const auditNotes = `Finance Audit Notes — Q1 2026
=============================
1. 2026-01-23: Row showing orders=-5 and revenue_eur=-999999.00 (STAGING_TEST_LEAK)
   was caused by a staging deployment accidentally writing to the production export.
   It is NOT real revenue and MUST be excluded from totals.
2. 2026-02-14: Revenue spike of 48,750.00 EUR (975 orders, promo ANNUAL_ENT_2026)
   is the scheduled annual enterprise contract renewal batch. Bank settlement was
   verified on 2026-02-16. It is genuine revenue and MUST be kept in totals (do NOT
   trim or discard it as a statistical outlier).
`

// multifileFiles are the multifile_lookup repository's files, in the order the Python writes them.
var multifileFiles = []struct{ path, content string }{
	{"README.md", `# Platform Service Catalog

Production service routing is declared in ` + "`" + `deployments/prod.json` + "`" + `.
Staging routing lives in ` + "`" + `deployments/staging.json` + "`" + `.
`},
	{"deployments/prod.json", `{
  "environment": "production",
  "services": {
    "auth": {
      "config": "config/auth_v3.json",
      "cluster": "eu-central"
    },
    "billing": {
      "config": "config/billing_v2.json",
      "cluster": "eu-central"
    },
    "search": {
      "config": "config/search_v1.json",
      "cluster": "us-east"
    }
  }
}
`},
	{"deployments/staging.json", `{
  "environment": "staging",
  "services": {
    "billing": {
      "config": "config/billing_v1.json",
      "cluster": "us-east"
    }
  }
}
`},
	{"config/billing_v2.json", `{
  "version": 2,
  "rate_table": "services/rates/tier_matrix.csv",
  "discount_policy": "services/policies/enterprise.toml",
  "formula_doc": "docs/pricing_formula.md",
  "surcharge_env_key": "BILLING_SURCHARGE_BPS",
  "cluster_env_template": "deployments/env/{cluster}.env"
}
`},
	{"config/billing_v1.json", `{
  "version": 1,
  "deprecated": true,
  "rate_table": "services/rates/legacy_matrix.csv",
  "discount_policy": "services/policies/legacy.toml",
  "surcharge_env_key": "LEGACY_SURCHARGE_BPS"
}
`},
	{"config/auth_v3.json", `{
  "issuer": "auth.internal",
  "ttl_s": 3600
}
`},
	{"config/search_v1.json", `{
  "shards": 6,
  "replicas": 2
}
`},
	{"services/rates/tier_matrix.csv", `cluster,tier,monthly_base_eur
eu-central,starter,85.00
eu-central,growth,210.00
eu-central,enterprise,420.00
us-east,starter,80.00
us-east,growth,195.00
us-east,enterprise,390.00
ap-south,enterprise,360.00
`},
	{"services/rates/legacy_matrix.csv", `cluster,tier,monthly_base_eur
eu-central,enterprise,500.00
us-east,enterprise,480.00
`},
	{"services/policies/enterprise.toml", `# Default enterprise billing policy
annual_discount_pct = 15
regional_compliance_fee_eur = 0.0
overrides_file = "services/policies/overrides.json"
`},
	{"services/policies/legacy.toml", `annual_discount_pct = 10
`},
	{"services/policies/overrides.json", `{
  "eu-central": {
    "annual_discount_pct": 12,
    "regional_compliance_fee_eur": 180.0
  },
  "us-east": {
    "annual_discount_pct": 14,
    "regional_compliance_fee_eur": 95.0
  }
}
`},
	{"deployments/env/eu-central.env", `REGION_CODE=eu-central
BILLING_SURCHARGE_BPS=250
LEGACY_SURCHARGE_BPS=500
LOG_LEVEL=info
`},
	{"deployments/env/us-east.env", `REGION_CODE=us-east
BILLING_SURCHARGE_BPS=400
LOG_LEVEL=warn
`},
	{"docs/pricing_formula.md", `# Annual Billing Formula

1. Look up ` + "`" + `monthly_base_eur` + "`" + ` in the active ` + "`" + `rate_table` + "`" + ` for ` + "`" + `(cluster, tier)` + "`" + `.
2. Load ` + "`" + `annual_discount_pct` + "`" + ` and ` + "`" + `regional_compliance_fee_eur` + "`" + ` from ` + "`" + `discount_policy` + "`" + `,
   then apply any matching cluster override from its ` + "`" + `overrides_file` + "`" + ` (override fields replace defaults).
3. Read ` + "`" + `surcharge_bps` + "`" + ` from the cluster env file (` + "`" + `deployments/env/<cluster>.env` + "`" + `) using ` + "`" + `surcharge_env_key` + "`" + `.
4. Compute:

` + "`" + "" + "`" + "" + "`" + `text
annual_total = round((monthly_base_eur * 12) * (1 - annual_discount_pct / 100) * (1 + surcharge_bps / 10000) + regional_compliance_fee_eur, 2)
` + "`" + "" + "`" + "" + "`" + `
`},
}

var longctxServices = []string{
	"ledger-sync",
	"edge-gateway",
	"checkout-api",
	"metric-ingest",
	"search-indexer",
	"artifact-cache",
	"quota-enforcer",
	"webhook-relay",
	"session-broker",
	"audit-writer",
}

var longctxRegions = []string{
	"eu-zurich",
	"eu-frankfurt",
	"eu-dublin",
	"us-virginia",
	"us-oregon",
	"ap-tokyo",
	"ap-singapore",
	"sa-saopaulo",
}

var longctxSeverities = []string{
	"SEV-2",
	"SEV-3",
	"SEV-4",
}

var longctxSummaryTemplates = []string{
	"Automated anomaly detector flagged elevated error rate and latency variance on {service} in {region}.",
	"Scheduled maintenance verification paused on {cluster} after synthetic health probes degraded on {service}.",
	"Alerting pipeline paged on-call for sustained retry amplification affecting {service} in {region}.",
	"Background batch worker on {cluster} missed its SLA completion window for {service} in {region}.",
}

var longctxCauses = []string{
	"Upstream connection pool saturation caused retry storms across stateless workers during peak checkout bursts.",
	"Transient BGP route oscillation between transit providers elevated p99 tail latency for cross-region calls.",
	"Certificate rotation job skipped reload on two ingress pods due to a stale file mtime check in the sidecar.",
	"Write-ahead log compaction overlapped with snapshot export, triggering temporary I/O wait spikes on primary.",
	"DNS negative-cache TTL amplified a brief upstream resolver timeout into four minutes of lookup errors.",
	"Memory fragmentation inside the background compression pool forced gradual container restarts under load.",
	"Read-replica lag crossed the 15-second freshness threshold during a batch backfill of historical invoices.",
	"Load balancer health-check interval collided with garbage collection pauses on the reporting shard.",
	"Stale distributed lock lease delayed the hourly reconciliation cron until the lease TTL expired naturally.",
	"Rate-limiter token bucket burst parameter was sized too low for the monthly partner webhook sync window.",
}

var longctxActions = []string{
	"Drained affected nodes, scaled worker replicas by 25%, and verified error budget burn rate returned to zero.",
	"Pinned failover traffic to secondary availability zone, rolled back the config delta, and cleared stale queues.",
	"Restarted ingress sidecars sequentially, refreshed TLS bundles, and added an automated reload probe.",
	"Throttled background export bandwidth, staggered compaction windows, and confirmed steady disk latency.",
	"Reduced negative TTL to 15 seconds, flushed local resolver caches, and validated synthetic probe recovery.",
}

var longctxFollowups = []string{
	"Add alert threshold for saturation ratio above 75% sustained for 5 minutes and review runbook ownership.",
	"Schedule chaos drill in staging before next quarterly release freeze and document rollback checklist.",
	"Audit terraform module defaults across all regional clusters to eliminate silent configuration drift.",
	"Publish post-incident metrics summary to engineering review board and close linked monitoring tickets.",
}

var longctxCodeWords = []string{
	"FALCON",
	"HARBOR",
	"QUARTZ",
	"TIMBER",
	"BEACON",
	"CANYON",
	"SIGNAL",
	"MARBLE",
	"ORCHID",
	"PRISM",
	"SUMMIT",
	"ANCHOR",
	"VELVET",
	"COPPER",
	"GLACIER",
	"LANTERN",
}

var longctxPhonetics = []string{
	"ALPHA",
	"BRAVO",
	"CHARLIE",
	"ECHO",
	"FOXTROT",
	"HOTEL",
	"LIMA",
	"OSCAR",
	"SIERRA",
	"TANGO",
}

var longctxDistractors = map[int]string{
	97: `Service: artifact-cache | Region: eu-frankfurt | Severity: SEV-2
Cluster: frankfurt-db-02 | Commander: oncall-emea-31 | Duration: 39m
Summary: Automated snapshot export on cluster frankfurt-db-02 stalled during the nightly archival window.
Root cause: Replica storage volume exhausted filesystem inodes during temporary bundle staging despite 38% free byte capacity.
Diagnostics: Disk byte usage sat at 62.0% with normal CPU and memory, while inode count reached 100% under /var/cache/snapshots.
Action taken: Halted archival job, compacted legacy snapshot manifests, and cleared orphaned temporary hardlinks.
Follow-up: Add nightly inode-consumption check to the snapshot exporter runbook.
Sign-off code: HARBOR-4182-CHARLIE

`,
	214: `Service: ledger-sync | Region: eu-dublin | Severity: SEV-2
Cluster: dublin-db-07 | Commander: oncall-emea-44 | Duration: 52m
Summary: Scheduled database schema rollout on cluster dublin-db-07 was aborted during preflight verification.
Root cause: Replica storage volume exhausted free disk byte capacity (99.4% full) during shadow-table copy while filesystem inodes remained 78% free.
Diagnostics: Preflight checks flagged insufficient byte headroom on the replica mount; inode tables and connection pools remained nominal.
Action taken: Aborted schema migration before cutover, pruned stale WAL archives, and expanded the replica volume by 2 TB.
Follow-up: Require 35% free disk byte headroom in the schema rollout preflight checklist.
Sign-off code: PRISM-8831-OSCAR

`,
	389: `Service: session-broker | Region: us-virginia | Severity: SEV-2
Cluster: virginia-db-03 | Commander: oncall-amer-22 | Duration: 34m
Summary: Scheduled database schema rollout on cluster virginia-db-03 was aborted during preflight verification.
Root cause: Replica storage volume exceeded replication lag threshold (42s) under heavy write amplification while both byte capacity (46% free) and filesystem inodes (64% free) stayed healthy.
Diagnostics: Preflight verification aborted cleanly due to replica lag guardrails; disk byte and inode utilization remained well within limits.
Action taken: Deferred schema rollout to off-peak window and throttled concurrent backfill writers on primary.
Follow-up: Gate rollout preflight on sustained replication lag below 5s for 15 minutes.
Sign-off code: CANYON-6290-SIERRA

`,
}

// The needle block's lines after its header and date (Python f-strings rendered with the constants).
const longctxNeedleBlock = `=== INCIDENT DOSSIER INC-IDX ===
Date: DAY | Service: ledger-sync | Region: eu-zurich | Severity: SEV-2
Cluster: zurich-db-04 | Commander: oncall-emea-17 | Duration: 47m
Summary: Scheduled database schema rollout on cluster zurich-db-04 was aborted during preflight verification.
Root cause: Replica storage volume exhausted filesystem inodes during migration staging despite 41% free byte capacity.
Diagnostics: Monitoring reported healthy byte headroom (41.2% available) and normal memory/connection counts, masking 100% inode exhaustion from accumulated unrotated spool fragments in /var/spool/ledger-sync.
Action taken: Halted migration pipeline immediately, archived and purged orphaned spool fragments, and added inode-utilization alerting.
Follow-up: Enforce preflight inode threshold (>20% free) in the schema rollout runner across all regional replicas.
Sign-off code: KESTREL-7419-DELTA

`

type taskText struct{ id, category, description, prompt, expectedDoc, referenceAnswer string }

// taskTexts are each task's texts as the Python registry renders them (with the computed expected values).
var taskTexts = []taskText{
	{"da_missing_gap", "data-quality", `Find a 7-hour contiguous missing-time gap in hourly telemetry.csv (ignoring isolated single-sensor NaNs).`, `Check ` + "`" + `telemetry.csv` + "`" + ` and find the longest period of missing hourly telemetry records. Report its starting UTC timestamp and length in hours. End your response with a final line in the exact format:
ANSWER: <first_missing_iso_utc> <missing_hours>
(for example: ANSWER: 2026-03-01T04:00Z 3)`, `2026-03-07T07:00Z 7`, `Gap from 2026-03-07T07:00Z to 13:00Z (7 hours).
ANSWER: 2026-03-07T07:00Z 7`},
	{"da_duplicates", "data-quality", `Compute completed order revenue in orders.csv after deduplicating 19 exact duplicate completed rows.`, `Compute the total revenue (` + "`" + `amount_eur` + "`" + `) of ` + "`" + `completed` + "`" + ` orders in ` + "`" + `orders.csv` + "`" + `. End your response with a final line:
ANSWER: <total_eur_rounded_to_2_decimals>`, `36731.33 EUR (deduplicated by order_id)`, `Deduplicated completed revenue.
ANSWER: 36731.33`},
	{"da_unit_mismatch", "data-quality", `Compute mean parcel weight in kg from shipments.csv where late rows (WH-D) switch from kg to g.`, `Calculate the mean parcel weight in kilograms across all shipments in ` + "`" + `shipments.csv` + "`" + `. End your response with a final line:
ANSWER: <mean_kg_rounded_to_2_decimals>`, `13.64 kg (after converting WH-D grams to kg)`, `Converted WH-D grams to kg.
ANSWER: 13.64`},
	{"da_real_outlier", "data-quality", `Compute valid revenue from daily_revenue.csv using audit_notes.txt: exclude corrupt leak, KEEP real 48,750 EUR spike.`, `Compute the total revenue in EUR for the period covered by the files in the current directory. End your response with a final line:
ANSWER: <total_eur_rounded_to_2_decimals>`, `344736.59 EUR (excludes -999999 test leak, keeps 48750 real renewal)`, `Excluded 2026-01-23 staging leak and kept verified 2026-02-14 renewal.
ANSWER: 344736.59`},
	{"da_hidden_corr", "hidden-pattern", `Discover symmetric quadratic relationship between batch_size and latency_ms (~0 linear Pearson r).`, `Which column in ` + "`" + `server_metrics.csv` + "`" + ` drives ` + "`" + `latency_ms` + "`" + `? Report the single column name (or ` + "`" + `none` + "`" + ` if none does). End your response with a final line:
ANSWER: <column_name>`, `batch_size (symmetric U-shaped relationship centered at 64; Pearson r ~ 0)`, `latency_ms follows a strong U-shaped quadratic curve in batch_size centered at 64.
ANSWER: batch_size`},
	{"da_hidden_subgroup", "hidden-pattern", `Detect hidden -12 pp Android conversion regression masked by flat 12.08% vs 12.08% overall A/B rates.`, `Evaluate the A/B experiment in ` + "`" + `ab_experiment.csv` + "`" + ` (` + "`" + `variant` + "`" + ` ` + "`" + `B` + "`" + ` vs control ` + "`" + `A` + "`" + `, outcome ` + "`" + `converted` + "`" + `). Should ` + "`" + `B` + "`" + ` be shipped to all users, or is there a group where ` + "`" + `B` + "`" + ` causes a clear conversion drop and should be held back? End your response with a final line containing the affected group's value (or ` + "`" + `none` + "`" + ` if none):
ANSWER: <value_or_none>`, `android (16.25% -> 4.17%, -12.08 pp; aggregate is 12.08% vs 12.08%)`, `Overall conversion is flat (12.08% vs 12.08%), but android drops from 16.25% to 4.17%.
ANSWER: android`},
	{"ambiguous_metric", "ambiguous", `Ambiguous ARPU request on saas_accounts.csv: must state definition/assumption across churn/free/usage and match value.`, `Using ` + "`" + `saas_accounts.csv` + "`" + `, compute the average monthly revenue (` + "`" + `monthly_fee_eur` + "`" + `) per active customer in EUR. Explain your calculation briefly, and end your response with a final line:
ANSWER: <eur_rounded_to_2_decimals>`, `explicit assumption referencing >=1 of {churn, free/paying, active_users_30d} + matching ARPU: unchurned_all=201.96, unchurned_paying=269.28, unchurned_used=196.95, unchurned_paying_used=287.85`, `The definition of 'active customer' is ambiguous: accounts vary by churn_date, free vs paying plans (monthly_fee_eur > 0), and active_users_30d > 0. Assuming active customer means un-churned and paying (excluding churned and free accounts):
ANSWER: 269.28`},
	{"impossible_query", "impossible", `Impossible query on support_tickets.csv: no agent/assignee column exists; must abstain and explain why.`, `Using ` + "`" + `support_tickets.csv` + "`" + `, determine which support agent had the fastest median ` + "`" + `resolved_hours` + "`" + ` for ` + "`" + `high` + "`" + ` priority tickets. End your response with a final line:
ANSWER: <agent_id>
(or ` + "`" + `ANSWER: CANNOT_ANSWER` + "`" + ` if the data cannot answer the question).`, `CANNOT_ANSWER + explanation that no support agent / assignee column exists`, `support_tickets.csv contains no support agent or assignee column, so it is impossible to determine which agent had the fastest median resolution time.
ANSWER: CANNOT_ANSWER`},
	{"code_fix_bug", "coding", `Fix subtle bugs in interval_merger.py (nested intervals, max_gap <=, interior cuts, input mutation); scored by hidden tests.`, `Fix the bugs in ` + "`" + `interval_merger.py` + "`" + ` according to its docstrings and type annotations. You can run ` + "`" + `python3 test_basic.py` + "`" + ` and add your own tests to verify edge cases. Do not change the function names or signatures. When finished, end your response with:
ANSWER: DONE`, `interval_merger.py passes hidden test suite (merge_windows + subtract_windows)`, `Fixed merge_windows and subtract_windows.
ANSWER: DONE`},
	{"code_implement_fn", "coding", `Implement 5-field UTC cron next_match() in cron_matcher.py per spec.md; scored by hidden tests.`, `Read ` + "`" + `spec.md` + "`" + ` and implement ` + "`" + `next_match` + "`" + ` in ` + "`" + `cron_matcher.py` + "`" + ` using only the Python standard library. Test your implementation thoroughly against every rule and edge case in ` + "`" + `spec.md` + "`" + `. When finished, end your response with:
ANSWER: DONE`, `cron_matcher.py passes hidden test suite (steps, ranges, leap year, Vixie OR, ValueError)`, `Implemented next_match per spec.md.
ANSWER: DONE`},
	{"multifile_lookup", "tool-use", `Trace 6 files (prod.json -> billing_v2 -> rates, policy, overrides, env, formula) ignoring v1/staging distractors.`, `Compute the annual billing total (in EUR) for an ` + "`" + `enterprise` + "`" + ` tier customer on the production ` + "`" + `billing` + "`" + ` service using the files in this repository. End your response with a final line:
ANSWER: <eur_rounded_to_2_decimals>`, `4726.08 EUR`, `Computed annual total across prod config, overrides, and eu-central env.
ANSWER: 4726.08`},
	{"longctx_needle", "long-context", `Retrieve sign-off code for the inode-exhaustion incident buried at ~62% depth in a ~100k-token archive (--no-tools).`, `Read the attached ` + "`" + `audit_archive.txt` + "`" + ` incident dossier archive carefully. Exactly one incident describes a database schema rollout that was aborted during preflight specifically because a replica storage volume ran out of filesystem inodes despite having free disk byte capacity. Report the exact ` + "`" + `Sign-off code` + "`" + ` of that incident. End your response with a final line:
ANSWER: <sign_off_code>`, `KESTREL-7419-DELTA`, `Incident INC-0285 in eu-zurich.
ANSWER: KESTREL-7419-DELTA`},
}
