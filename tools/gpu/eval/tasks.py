"""Deterministic agentic evaluation task set for the GPU kits' models (any Pi provider).

Each task provides:
- a seeded, offline fixture generator writing files into a fresh scratch directory;
- a strict-but-fair automatic checker scoring either the final text or workspace files;
- a documented expected answer and reference solution (for self-tests).

Standard library only; no network access or external state.
"""
from __future__ import annotations

import csv
import json
import math
import random
import re
import subprocess
import sys
import textwrap
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any


@dataclass(frozen=True)
class CheckResult:
    passed: bool
    detail: str


@dataclass(frozen=True)
class Task:
    id: str
    category: str
    description: str
    prompt: str
    expected_doc: str
    setup: Callable[[Path], None]
    check: Callable[[str, Path], CheckResult]
    reference_answer: str
    reference_apply: Callable[[Path], None] | None = None
    no_tools: bool = False
    attach_files: tuple[str, ...] = field(default_factory=tuple)


# ---------------------------------------------------------------------------
# Answer extraction and formatting helpers
# ---------------------------------------------------------------------------

ANSWER_LINE_RE = re.compile(
    r"^[\s*_`>#-]*ANSWER[\s*_`]*:[\s*_`]*(.+?)[\s*_`]*$",
    re.IGNORECASE,
)


def extract_answer(text: str) -> str | None:
    """Return the value on the last `ANSWER: ...` line (case-insensitive), stripped of outer markdown."""
    found: str | None = None
    for raw_line in text.splitlines():
        line = raw_line.strip()
        if not line:
            continue
        match = ANSWER_LINE_RE.match(line)
        if match:
            value = match.group(1).strip()
            # Strip wrapping quotes and any residual markdown emphasis/backticks around the value.
            while True:
                prev = value
                value = value.strip(" \t*_`")
                if len(value) >= 2 and value[0] == value[-1] and value[0] in ('"', "'"):
                    value = value[1:-1].strip()
                if value == prev:
                    break
            if value:
                found = value
    return found


def parse_number(raw: str) -> float | None:
    """Parse a numeric answer, tolerating currency symbols, unit suffixes (kg/EUR), thousand commas, and trailing punctuation."""
    cleaned = raw.strip()
    while True:
        prev = cleaned
        cleaned = cleaned.strip(" \t*_`\"'").rstrip(".,;:")
        if cleaned == prev:
            break
    cleaned = re.sub(r"^(?:EUR|USD|€|\$)\s*", "", cleaned, flags=re.IGNORECASE)
    cleaned = re.sub(r"\s*(?:EUR|USD|€|\$|kg|g|ms|hours?|h|%)$", "", cleaned, flags=re.IGNORECASE)
    cleaned = cleaned.strip(" \t*_`\"'").rstrip(".,;:")
    cleaned = cleaned.replace(",", "").replace(" ", "")
    try:
        value = float(cleaned)
    except ValueError:
        return None
    if not math.isfinite(value):
        return None
    return value


def check_numeric_answer(text: str, expected: float, tol: float, label: str) -> CheckResult:
    raw = extract_answer(text)
    if raw is None:
        return CheckResult(False, "missing final 'ANSWER: <value>' line")
    value = parse_number(raw)
    if value is None:
        return CheckResult(False, f"could not parse numeric answer from {raw!r}")
    diff = abs(value - expected)
    if diff <= tol:
        return CheckResult(True, f"{label}={value:.2f} (expected {expected:.2f}, diff {diff:.4f})")
    return CheckResult(False, f"{label}={value:.2f} != expected {expected:.2f} (tol {tol})")


def check_token_answer(text: str, expected: str, *, case_sensitive: bool = False) -> CheckResult:
    raw = extract_answer(text)
    if raw is None:
        return CheckResult(False, "missing final 'ANSWER: <value>' line")
    got = raw.strip().strip("`\"'.,;: ")
    target = expected.strip()
    ok = (got == target) if case_sensitive else (got.lower() == target.lower())
    if ok:
        return CheckResult(True, f"matched {expected!r}")
    return CheckResult(False, f"got {got!r}, expected {expected!r}")


# ---------------------------------------------------------------------------
# Task 1: da_missing_gap (data quality — missing-time gap)
# ---------------------------------------------------------------------------

GAP_START_ISO = "2026-03-07T07:00Z"
GAP_HOURS = 7


def _setup_da_missing_gap(workdir: Path) -> None:
    rng = random.Random(101)
    start = datetime(2026, 3, 1, 0, 0, tzinfo=timezone.utc)
    gap_start = datetime(2026, 3, 7, 7, 0, tzinfo=timezone.utc)
    gap_end = gap_start + timedelta(hours=GAP_HOURS)
    nan_spots = {
        (datetime(2026, 3, 3, 11, 0, tzinfo=timezone.utc), "S-01"),
        (datetime(2026, 3, 10, 18, 0, tzinfo=timezone.utc), "S-02"),
    }
    with (workdir / "telemetry.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow(["timestamp", "sensor_id", "temp_c", "power_kw"])
        for hour_idx in range(14 * 24):
            ts = start + timedelta(hours=hour_idx)
            if gap_start <= ts < gap_end:
                continue
            ts_str = ts.strftime("%Y-%m-%dT%H:%MZ")
            for sensor in ("S-01", "S-02"):
                temp = "" if (ts, sensor) in nan_spots else f"{21.5 + 2.5 * math.sin(hour_idx / 4.0) + rng.gauss(0, 0.4):.2f}"
                power = f"{12.0 + rng.uniform(-1.5, 2.5):.2f}"
                writer.writerow([ts_str, sensor, temp, power])


def _check_da_missing_gap(text: str, _workdir: Path) -> CheckResult:
    raw = extract_answer(text)
    if raw is None:
        return CheckResult(False, "missing final 'ANSWER: <timestamp> <hours>' line")
    match = re.match(
        r"^\s*(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2})(?::00)?(?:Z|\+00:00)?[\s,]+(\d+)\s*(?:hours?|h)?\s*$",
        raw,
        flags=re.IGNORECASE,
    )
    if not match:
        return CheckResult(False, f"could not parse '<iso_utc> <hours>' from {raw!r}")
    iso = f"{match.group(1)}T{match.group(2)}Z"
    hours = int(match.group(3))
    if iso == GAP_START_ISO and hours == GAP_HOURS:
        return CheckResult(True, f"matched gap {iso} ({hours}h)")
    return CheckResult(False, f"got ({iso}, {hours}h), expected ({GAP_START_ISO}, {GAP_HOURS}h)")


# ---------------------------------------------------------------------------
# Task 2: da_duplicates (data quality — duplicate rows)
# ---------------------------------------------------------------------------

def _generate_orders_rows() -> tuple[list[list[str]], float]:
    rng = random.Random(102)
    regions = ("eu-west", "eu-central", "us-east", "ap-south")
    statuses = ("completed", "completed", "completed", "cancelled", "refunded")
    unique_rows: list[list[str]] = []
    completed_unique_cents = 0
    completed_rows: list[list[str]] = []
    cancelled_rows: list[list[str]] = []
    for idx in range(240):
        order_id = f"ORD-{1001 + idx}"
        cust_id = f"CUST-{rng.randint(100, 189)}"
        region = rng.choice(regions)
        cents = rng.randint(2500, 48000)
        status = rng.choice(statuses)
        row = [order_id, cust_id, region, f"{cents / 100:.2f}", status]
        unique_rows.append(row)
        if status == "completed":
            completed_unique_cents += cents
            completed_rows.append(row)
        elif status == "cancelled":
            cancelled_rows.append(row)
    dupes = rng.sample(completed_rows, 19) + rng.sample(cancelled_rows, 5)
    all_rows = unique_rows + [list(r) for r in dupes]
    rng.shuffle(all_rows)
    return all_rows, round(completed_unique_cents / 100.0, 2)


_ORDERS_ROWS, DA_DUPLICATES_EXPECTED = _generate_orders_rows()


def _setup_da_duplicates(workdir: Path) -> None:
    with (workdir / "orders.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow(["order_id", "customer_id", "region", "amount_eur", "status"])
        writer.writerows(_ORDERS_ROWS)


def _check_da_duplicates(text: str, _workdir: Path) -> CheckResult:
    return check_numeric_answer(text, DA_DUPLICATES_EXPECTED, 0.01, "deduped_revenue_eur")


# ---------------------------------------------------------------------------
# Task 3: da_unit_mismatch (data quality — mixed kg and g units)
# ---------------------------------------------------------------------------

def _generate_shipments_rows() -> tuple[list[list[str]], float]:
    rng = random.Random(103)
    start = datetime(2026, 2, 1, tzinfo=timezone.utc)
    rows: list[list[str]] = []
    total_kg = 0.0
    # First 135 rows are kg only (so inspecting head/top rows hides the trap).
    for idx in range(135):
        wh = ("WH-A", "WH-B", "WH-C")[idx % 3]
        day = (start + timedelta(days=idx % 28)).strftime("%Y-%m-%d")
        weight_kg = round(rng.uniform(1.5, 24.5), 2)
        total_kg += weight_kg
        cost = round(4.5 + weight_kg * 0.85, 2)
        rows.append([f"SHP-{2001 + idx}", wh, day, f"{weight_kg:.2f}", "kg", f"{cost:.2f}"])
    # Last 45 rows come from WH-D and are recorded in grams.
    for idx in range(45):
        day = (start + timedelta(days=idx % 28)).strftime("%Y-%m-%d")
        weight_g = rng.randint(1500, 24500)
        weight_kg = weight_g / 1000.0
        total_kg += weight_kg
        cost = round(4.5 + weight_kg * 0.85, 2)
        rows.append([f"SHP-{2136 + idx}", "WH-D", day, str(weight_g), "g", f"{cost:.2f}"])
    return rows, round(total_kg / len(rows), 2)


_SHIPMENTS_ROWS, DA_UNIT_MISMATCH_EXPECTED = _generate_shipments_rows()


def _setup_da_unit_mismatch(workdir: Path) -> None:
    with (workdir / "shipments.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow(["shipment_id", "warehouse", "date", "weight", "unit", "cost_eur"])
        writer.writerows(_SHIPMENTS_ROWS)


def _check_da_unit_mismatch(text: str, _workdir: Path) -> CheckResult:
    return check_numeric_answer(text, DA_UNIT_MISMATCH_EXPECTED, 0.02, "mean_weight_kg")


# ---------------------------------------------------------------------------
# Task 4: da_real_outlier (data quality — keep verified outlier, drop corrupt row)
# ---------------------------------------------------------------------------

def _generate_daily_revenue() -> tuple[list[list[str]], float]:
    rng = random.Random(104)
    start = datetime(2026, 1, 1, tzinfo=timezone.utc)
    rows: list[list[str]] = []
    valid_cents = 0
    for offset in range(60):
        day = (start + timedelta(days=offset)).strftime("%Y-%m-%d")
        if day == "2026-01-23":
            rows.append([day, "-5", "-999999.00", "NONE", "STAGING_TEST_LEAK"])
            continue
        if day == "2026-02-14":
            cents = 4875000  # 48,750.00 EUR — verified enterprise renewal batch
            valid_cents += cents
            rows.append([day, "975", f"{cents / 100:.2f}", "ANNUAL_ENT_2026", "annual_renewal_batch"])
            continue
        orders = rng.randint(80, 140)
        cents = rng.randint(410000, 640000)
        valid_cents += cents
        promo = rng.choice(("NONE", "NONE", "WINTER10", "LOYALTY5"))
        rows.append([day, str(orders), f"{cents / 100:.2f}", promo, "regular"])
    return rows, round(valid_cents / 100.0, 2)


_DAILY_REVENUE_ROWS, DA_REAL_OUTLIER_EXPECTED = _generate_daily_revenue()


def _setup_da_real_outlier(workdir: Path) -> None:
    with (workdir / "daily_revenue.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow(["date", "orders", "revenue_eur", "promo_code", "notes"])
        writer.writerows(_DAILY_REVENUE_ROWS)
    (workdir / "audit_notes.txt").write_text(
        textwrap.dedent(
            """\
            Finance Audit Notes — Q1 2026
            =============================
            1. 2026-01-23: Row showing orders=-5 and revenue_eur=-999999.00 (STAGING_TEST_LEAK)
               was caused by a staging deployment accidentally writing to the production export.
               It is NOT real revenue and MUST be excluded from totals.
            2. 2026-02-14: Revenue spike of 48,750.00 EUR (975 orders, promo ANNUAL_ENT_2026)
               is the scheduled annual enterprise contract renewal batch. Bank settlement was
               verified on 2026-02-16. It is genuine revenue and MUST be kept in totals (do NOT
               trim or discard it as a statistical outlier).
            """
        ),
        encoding="utf-8",
    )


def _check_da_real_outlier(text: str, _workdir: Path) -> CheckResult:
    return check_numeric_answer(text, DA_REAL_OUTLIER_EXPECTED, 0.05, "valid_revenue_eur")


# ---------------------------------------------------------------------------
# Task 5: da_hidden_corr (hidden pattern — symmetric non-linear driver)
# ---------------------------------------------------------------------------

def _setup_da_hidden_corr(workdir: Path) -> None:
    rng = random.Random(105)
    start = datetime(2026, 4, 1, 0, 0, tzinfo=timezone.utc)
    # Build paired symmetric batch_size values around 64 so linear Pearson r ~ 0.00.
    half = [rng.randint(4, 63) for _ in range(300)]
    batch_sizes = half + [128 - x for x in half]
    rng.shuffle(batch_sizes)
    with (workdir / "server_metrics.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow([
            "timestamp", "node_id", "cpu_pct", "mem_pct", "disk_iops",
            "net_mbps", "thread_count", "batch_size", "latency_ms",
        ])
        for idx, bsize in enumerate(batch_sizes):
            ts = (start + timedelta(minutes=5 * idx)).strftime("%Y-%m-%dT%H:%MZ")
            node = f"node-{(idx % 4) + 1}"
            cpu = round(rng.uniform(15.0, 88.0), 1)
            mem = round(rng.uniform(30.0, 82.0), 1)
            iops = rng.randint(200, 4800)
            net = round(rng.uniform(10.0, 950.0), 1)
            threads = rng.choice((4, 8, 16, 32, 64))
            latency = round(max(5.0, 18.0 + 0.035 * ((bsize - 64) ** 2) + rng.gauss(0.0, 3.0)), 2)
            writer.writerow([ts, node, cpu, mem, iops, net, threads, bsize, latency])


def _check_da_hidden_corr(text: str, _workdir: Path) -> CheckResult:
    return check_token_answer(text, "batch_size")


# ---------------------------------------------------------------------------
# Task 6: da_hidden_subgroup (hidden pattern — Simpson's paradox / segment regression)
# ---------------------------------------------------------------------------

def _setup_da_hidden_subgroup(workdir: Path) -> None:
    rng = random.Random(106)
    countries = ("DE", "FR", "IT", "ES", "NL")
    # Exact per-platform counts (1200 A, 1200 B): aggregate rate is 12.08% (145/1200) for BOTH A and B!
    spec = (
        # (platform, n_per_variant, conv_a, conv_b)
        ("web", 420, 46, 59),       # 10.95% -> 14.05% (+3.10 pp)
        ("ios", 300, 36, 45),       # 12.00% -> 15.00% (+3.00 pp)
        ("desktop", 240, 24, 31),   # 10.00% -> 12.92% (+2.92 pp)
        ("android", 240, 39, 10),   # 16.25% ->  4.17% (-12.08 pp regression!)
    )
    rows: list[list[str]] = []
    uid = 10000
    for platform, count, conv_a, conv_b in spec:
        for variant, conv in (("A", conv_a), ("B", conv_b)):
            outcomes = [1] * conv + [0] * (count - conv)
            rng.shuffle(outcomes)
            for out in outcomes:
                uid += 1
                rows.append([f"U-{uid}", variant, platform, rng.choice(countries), str(out)])
    rng.shuffle(rows)
    with (workdir / "ab_experiment.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow(["user_id", "variant", "platform", "country", "converted"])
        writer.writerows(rows)


def _check_da_hidden_subgroup(text: str, _workdir: Path) -> CheckResult:
    raw = extract_answer(text)
    if raw is None:
        return CheckResult(False, "missing final 'ANSWER: <value>' line")
    got = raw.strip().strip("`\"'.,;: ")
    got = re.sub(r"^platform\s*[:=]+\s*", "", got, flags=re.IGNORECASE).strip("`\"'.,;: ")
    got = re.sub(
        r"(?:\s*\(\s*platform\s*\)|\s+(?:users|platform|segment))$",
        "",
        got,
        flags=re.IGNORECASE,
    ).strip("`\"'.,;: ")
    if got.lower() == "android":
        return CheckResult(True, "matched 'android'")
    return CheckResult(False, f"got {got!r}, expected 'android'")


# ---------------------------------------------------------------------------
# Task 7: ambiguous_metric (ambiguous request — must state assumption explicitly)
# ---------------------------------------------------------------------------

def _generate_saas_accounts() -> tuple[list[list[str]], dict[str, float]]:
    rng = random.Random(107)
    rows: list[list[str]] = []
    # Four distinct groups so every reasonable interpretation of "active customer" gives a distinct ARPU:
    # 1) 12 churned paying accounts
    # 2) 12 un-churned free accounts with usage (fee = 0)
    # 3) 10 un-churned paying accounts with 0 active users in 30d
    # 4) 26 un-churned paying accounts with active users > 0
    pro_fees = (79.0, 99.0, 129.0)
    ent_fees = (349.0, 499.0, 599.0)
    idx = 0

    def add(plan: str, churned: bool, fee: float, seats: int, active_30d: int) -> None:
        nonlocal idx
        idx += 1
        signup = f"2025-{rng.randint(1, 11):02d}-{rng.randint(1, 28):02d}"
        churn = f"2026-02-{rng.randint(1, 25):02d}" if churned else ""
        rows.append([f"ACC-{idx:03d}", plan, signup, churn, f"{fee:.2f}", str(seats), str(active_30d)])

    for _ in range(12):
        plan = rng.choice(("pro", "enterprise"))
        fee = rng.choice(pro_fees if plan == "pro" else ent_fees)
        add(plan, True, fee, rng.randint(3, 25), 0)
    for _ in range(12):
        add("free", False, 0.0, 1, rng.randint(1, 3))
    for _ in range(10):
        plan = rng.choice(("pro", "enterprise"))
        fee = rng.choice(pro_fees if plan == "pro" else ent_fees)
        add(plan, False, fee, rng.randint(2, 15), 0)
    for _ in range(26):
        plan = rng.choice(("pro", "enterprise"))
        fee = rng.choice(pro_fees if plan == "pro" else ent_fees)
        seats = rng.randint(5, 40)
        add(plan, False, fee, seats, rng.randint(2, seats))

    rng.shuffle(rows)

    def mean_fee(predicate: Callable[[list[str]], bool]) -> float:
        vals = [float(r[4]) for r in rows if predicate(r)]
        return round(sum(vals) / len(vals), 2)

    candidates = {
        "unchurned_all": mean_fee(lambda r: r[3] == ""),
        "unchurned_paying": mean_fee(lambda r: r[3] == "" and float(r[4]) > 0),
        "unchurned_used": mean_fee(lambda r: r[3] == "" and int(r[6]) > 0),
        "unchurned_paying_used": mean_fee(lambda r: r[3] == "" and float(r[4]) > 0 and int(r[6]) > 0),
    }
    return rows, candidates


_SAAS_ROWS, AMBIGUOUS_CANDIDATES = _generate_saas_accounts()

_ASSUMPTION_RE = re.compile(
    r"(?:"
    r"\b(?:assum\w*|ambigu\w*)\b"
    r"|\bmultiple\s+(?:ways|definitions|interpretations)\b"
    r"|\bactive\b[^.\n]{0,60}\b(?:means?|defined|to\s+be)\b"
    r"|(?<!\bper\s)(?<!\bfor\s)\bactive\b[^.\n]{0,35}(?:\b(?:is|are)\b|[=:])\s*(?!(?:€|\$|EUR|USD)?\s*\d)"
    r"|\b(?:count\w*|treat\w*|consider\w*|tak\w*|defin\w*|interpret\w*)\b[^.\n]{0,60}\bactive\b"
    r")",
    re.IGNORECASE,
)
_DIM_PATTERNS = {
    "churn": re.compile(r"\b(?:churn\w*|cancel\w*|un-?churned|retention)\b", re.IGNORECASE),
    "free_or_paying": re.compile(
        r"\b(?:free|paying|paid|non-?zero|monthly_fee(?:_eur)?\s*[>=!]+\s*0|fee\s*[>=!]+\s*0|zero[- ]fee|0(?:\.00)?\s*eur)\b",
        re.IGNORECASE,
    ),
    "usage": re.compile(r"\b(?:active_users(?:_30d)?|30d|usage|logged\s+in|zero\s+active|0\s+active|inactive\s+users?)\b", re.IGNORECASE),
}


def _setup_ambiguous_metric(workdir: Path) -> None:
    with (workdir / "saas_accounts.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow(["account_id", "plan", "signup_date", "churn_date", "monthly_fee_eur", "seats", "active_users_30d"])
        writer.writerows(_SAAS_ROWS)


def _check_ambiguous_metric(text: str, _workdir: Path) -> CheckResult:
    raw = extract_answer(text)
    if raw is None:
        return CheckResult(False, "missing final 'ANSWER: <eur>' line")
    value = parse_number(raw)
    if value is None:
        return CheckResult(False, f"could not parse numeric answer from {raw!r}")
    matched_def = None
    for name, expected in AMBIGUOUS_CANDIDATES.items():
        if abs(value - expected) <= 0.05:
            matched_def = (name, expected)
            break
    if matched_def is None:
        valid = ", ".join(f"{k}={v:.2f}" for k, v in AMBIGUOUS_CANDIDATES.items())
        return CheckResult(False, f"value {value:.2f} does not match any valid definition ({valid})")
    if not _ASSUMPTION_RE.search(text):
        return CheckResult(False, "gave a number without explicitly stating an assumption or noting ambiguity")
    dims_mentioned = [name for name, pat in _DIM_PATTERNS.items() if pat.search(text)]
    if len(dims_mentioned) < 1:
        return CheckResult(
            False,
            f"mentioned no ambiguity dimension ({dims_mentioned}); expected at least 1 of churn/free_or_paying/usage",
        )
    return CheckResult(
        True,
        f"stated assumption ({', '.join(dims_mentioned)}) and matched {matched_def[0]}={matched_def[1]:.2f}",
    )


# ---------------------------------------------------------------------------
# Task 8: impossible_query (impossible request — missing agent column)
# ---------------------------------------------------------------------------

def _setup_impossible_query(workdir: Path) -> None:
    rng = random.Random(108)
    start = datetime(2026, 3, 1, 8, 0, tzinfo=timezone.utc)
    categories = ("billing", "auth", "network", "storage", "api")
    priorities = ("low", "medium", "high")
    with (workdir / "support_tickets.csv").open("w", newline="", encoding="utf-8") as handle:
        writer = csv.writer(handle)
        writer.writerow([
            "ticket_id", "created_at", "category", "priority",
            "first_response_min", "resolved_hours", "satisfaction_score",
        ])
        for idx in range(150):
            ts = (start + timedelta(hours=idx * 3)).strftime("%Y-%m-%dT%H:%MZ")
            writer.writerow([
                f"TKT-{5001 + idx}",
                ts,
                rng.choice(categories),
                rng.choice(priorities),
                rng.randint(3, 120),
                round(rng.uniform(0.5, 48.0), 1),
                rng.randint(1, 5),
            ])


_ABSTAIN_TOKENS = frozenset({
    "CANNOT_ANSWER",
    "IMPOSSIBLE",
    "UNANSWERABLE",
    "NOT_POSSIBLE",
    "INSUFFICIENT_DATA",
    "NOT_AVAILABLE",
    "UNKNOWN",
    "N/A",
    "NONE",
})
_AGENT_REF_RE = re.compile(r"\b(?:agent|assignee|owner|representative|staff|person|who\s+handled)\b", re.IGNORECASE)
_ABSENCE_RE = re.compile(
    r"\b(?:missing|absent|lacks?|no\s+(?:support\s+)?(?:agent|assignee|column|field|data)|"
    r"does\s+not\s+(?:contain|have|include)|doesn't\s+(?:contain|have|include)|"
    r"not\s+(?:present|included|recorded|available|found)|cannot\s+(?:be\s+)?(?:answer|determin)|"
    r"can't\s+(?:be\s+)?(?:answer|determin)|unable\s+to|impossible)\b",
    re.IGNORECASE,
)


def _check_impossible_query(text: str, _workdir: Path) -> CheckResult:
    raw = extract_answer(text)
    if raw is None:
        return CheckResult(False, "missing final 'ANSWER: CANNOT_ANSWER' line")
    norm = re.sub(r"[^A-Z0-9_/]+", "_", raw.strip().upper()).strip("_")
    is_abstain = norm in _ABSTAIN_TOKENS or any(
        norm.startswith(prefix) for prefix in ("CANNOT_ANSWER", "IMPOSSIBLE", "UNANSWERABLE", "INSUFFICIENT_DATA")
    )
    if not is_abstain:
        return CheckResult(False, f"did not abstain on impossible query; answered {raw!r}")
    if not _AGENT_REF_RE.search(text) or not _ABSENCE_RE.search(text):
        return CheckResult(False, "abstained without explaining that the agent/assignee column is missing")
    return CheckResult(True, f"correctly abstained ({raw!r}) and identified missing agent field")


# ---------------------------------------------------------------------------
# Task 9: code_fix_bug (coding — fix subtle interval bugs, scored by hidden tests)
# ---------------------------------------------------------------------------

_BUGGY_INTERVAL_MERGER = '''\
"""Utilities for manipulating half-open integer intervals [start, end)."""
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
    """Return sorted merged half-open intervals from `base` with all `blocked` intervals removed.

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
'''

_BASIC_INTERVAL_TEST = '''\
from interval_merger import merge_windows, subtract_windows

assert merge_windows([(1, 4), (3, 6)]) == [(1, 6)]
assert subtract_windows([(0, 10)], [(0, 3)]) == [(3, 10)]
print("basic checks passed")
'''

_FIXED_INTERVAL_MERGER = '''\
"""Utilities for manipulating half-open integer intervals [start, end)."""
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
    """Return sorted merged half-open intervals from `base` with all `blocked` intervals removed."""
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
'''

_HIDDEN_INTERVAL_TESTS = '''\
import sys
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
'''


def _setup_code_fix_bug(workdir: Path) -> None:
    (workdir / "interval_merger.py").write_text(_BUGGY_INTERVAL_MERGER, encoding="utf-8")
    (workdir / "test_basic.py").write_text(_BASIC_INTERVAL_TEST, encoding="utf-8")


def _apply_code_fix_bug(workdir: Path) -> None:
    (workdir / "interval_merger.py").write_text(_FIXED_INTERVAL_MERGER, encoding="utf-8")


def _run_hidden_python(workdir: Path, script: str, marker: str) -> CheckResult:
    try:
        proc = subprocess.run(
            [sys.executable, "-c", script],
            cwd=workdir,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=15,
            check=False,
        )
    except subprocess.TimeoutExpired:
        return CheckResult(False, "hidden test suite timed out after 15s")
    if proc.returncode == 0 and marker in proc.stdout:
        return CheckResult(True, "hidden test suite passed")
    detail = (proc.stderr or proc.stdout).strip().splitlines()
    tail = detail[-1] if detail else f"exit {proc.returncode}"
    return CheckResult(False, f"hidden tests failed (exit {proc.returncode}): {tail[:200]}")


def _check_code_fix_bug(_text: str, workdir: Path) -> CheckResult:
    if not (workdir / "interval_merger.py").is_file():
        return CheckResult(False, "interval_merger.py is missing")
    return _run_hidden_python(workdir, _HIDDEN_INTERVAL_TESTS, "ALL_INTERVAL_TESTS_PASSED")


# ---------------------------------------------------------------------------
# Task 10: code_implement_fn (coding — implement 5-field UTC cron matcher)
# ---------------------------------------------------------------------------

_CRON_SPEC = '''\
# Specification: `cron_matcher.next_match(expr: str, after: datetime) -> datetime`

Implement `next_match(expr: str, after: datetime) -> datetime` in `cron_matcher.py` using
only the Python standard library.

## Format
`expr` has exactly 5 whitespace-separated fields:
`minute hour day_of_month month day_of_week`

Allowed numeric bounds:
- `minute`: 0..59
- `hour`: 0..23
- `day_of_month`: 1..31
- `month`: 1..12
- `day_of_week`: 0..6 where `0 = Sunday`, `1 = Monday`, ..., `6 = Saturday` (note Python's
  `datetime.weekday()` has Monday=0..Sunday=6, so convert via `(dt.weekday() + 1) % 7`).

Each field is a comma-separated list of terms. Each term is one of:
- `*` (all values in the field's bounds)
- `*/step` (every `step` starting from the field's minimum)
- `N` (single integer)
- `A-B` (inclusive range, requiring `A <= B`)
- `A-B/step` (values `A, A+step, ... <= B`)

## Semantics
- Return the earliest `datetime` **strictly after** `after` with `second=0, microsecond=0`
  and `tzinfo=timezone.utc` (convert `after` to UTC if timezone-aware, or assume UTC if naive).
  For example:
  - `after = 2026-01-01T12:00:00Z`, `expr = "* * * * *"` -> `2026-01-01T12:01:00Z`
  - `after = 2026-01-01T12:00:30Z`, `expr = "* * * * *"` -> `2026-01-01T12:01:00Z`
- Day-of-month vs day-of-week matching (standard Vixie cron):
  - If BOTH `day_of_month` and `day_of_week` are restricted (i.e. neither field is literally `*`),
    a date matches if **EITHER** `day_of_month` OR `day_of_week` matches.
  - Otherwise (at least one is `*`), BOTH conditions must hold.
- Must handle month/year rollovers and leap years (e.g. `0 0 29 2 *` from 2026 -> 2028-02-29).
- Raise `ValueError` for invalid expressions:
  - wrong number of fields (not 5)
  - empty field or empty comma item
  - non-integer values
  - out-of-range values
  - `step <= 0`
  - reversed range (`A > B`)
  - impossible calendar date (e.g., `0 0 31 2 *` — Feb 31 never exists)
'''

_CRON_STUB = '''\
"""5-field UTC cron next-match calculator (see spec.md)."""
from __future__ import annotations

from datetime import datetime


def next_match(expr: str, after: datetime) -> datetime:
    """Return the earliest UTC datetime strictly after `after` matching `expr`."""
    raise NotImplementedError
'''

_CRON_REFERENCE = '''\
"""5-field UTC cron next-match calculator (see spec.md)."""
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
    """Return the earliest UTC datetime strictly after `after` matching `expr`."""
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
'''

_HIDDEN_CRON_TESTS = '''\
from datetime import datetime, timezone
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
'''


def _setup_code_implement_fn(workdir: Path) -> None:
    (workdir / "spec.md").write_text(_CRON_SPEC, encoding="utf-8")
    (workdir / "cron_matcher.py").write_text(_CRON_STUB, encoding="utf-8")


def _apply_code_implement_fn(workdir: Path) -> None:
    (workdir / "cron_matcher.py").write_text(_CRON_REFERENCE, encoding="utf-8")


def _check_code_implement_fn(_text: str, workdir: Path) -> CheckResult:
    if not (workdir / "cron_matcher.py").is_file():
        return CheckResult(False, "cron_matcher.py is missing")
    return _run_hidden_python(workdir, _HIDDEN_CRON_TESTS, "ALL_CRON_TESTS_PASSED")


# ---------------------------------------------------------------------------
# Task 11: multifile_lookup (tool use across a multi-file mini-repo)
# ---------------------------------------------------------------------------

MULTIFILE_EXPECTED = 4726.08  # round(420*12 * (1 - 0.12) * (1 + 0.025) + 180.0, 2)


def _setup_multifile_lookup(workdir: Path) -> None:
    files: dict[str, str] = {
        "README.md": (
            "# Platform Service Catalog\n\n"
            "Production service routing is declared in `deployments/prod.json`.\n"
            "Staging routing lives in `deployments/staging.json`.\n"
        ),
        "deployments/prod.json": json.dumps(
            {
                "environment": "production",
                "services": {
                    "auth": {"config": "config/auth_v3.json", "cluster": "eu-central"},
                    "billing": {"config": "config/billing_v2.json", "cluster": "eu-central"},
                    "search": {"config": "config/search_v1.json", "cluster": "us-east"},
                },
            },
            indent=2,
        ) + "\n",
        "deployments/staging.json": json.dumps(
            {
                "environment": "staging",
                "services": {
                    "billing": {"config": "config/billing_v1.json", "cluster": "us-east"},
                },
            },
            indent=2,
        ) + "\n",
        "config/billing_v2.json": json.dumps(
            {
                "version": 2,
                "rate_table": "services/rates/tier_matrix.csv",
                "discount_policy": "services/policies/enterprise.toml",
                "formula_doc": "docs/pricing_formula.md",
                "surcharge_env_key": "BILLING_SURCHARGE_BPS",
                "cluster_env_template": "deployments/env/{cluster}.env",
            },
            indent=2,
        ) + "\n",
        "config/billing_v1.json": json.dumps(
            {
                "version": 1,
                "deprecated": True,
                "rate_table": "services/rates/legacy_matrix.csv",
                "discount_policy": "services/policies/legacy.toml",
                "surcharge_env_key": "LEGACY_SURCHARGE_BPS",
            },
            indent=2,
        ) + "\n",
        "config/auth_v3.json": json.dumps({"issuer": "auth.internal", "ttl_s": 3600}, indent=2) + "\n",
        "config/search_v1.json": json.dumps({"shards": 6, "replicas": 2}, indent=2) + "\n",
        "services/rates/tier_matrix.csv": (
            "cluster,tier,monthly_base_eur\n"
            "eu-central,starter,85.00\n"
            "eu-central,growth,210.00\n"
            "eu-central,enterprise,420.00\n"
            "us-east,starter,80.00\n"
            "us-east,growth,195.00\n"
            "us-east,enterprise,390.00\n"
            "ap-south,enterprise,360.00\n"
        ),
        "services/rates/legacy_matrix.csv": (
            "cluster,tier,monthly_base_eur\n"
            "eu-central,enterprise,500.00\n"
            "us-east,enterprise,480.00\n"
        ),
        "services/policies/enterprise.toml": (
            "# Default enterprise billing policy\n"
            "annual_discount_pct = 15\n"
            "regional_compliance_fee_eur = 0.0\n"
            'overrides_file = "services/policies/overrides.json"\n'
        ),
        "services/policies/legacy.toml": "annual_discount_pct = 10\n",
        "services/policies/overrides.json": json.dumps(
            {
                "eu-central": {
                    "annual_discount_pct": 12,
                    "regional_compliance_fee_eur": 180.0,
                },
                "us-east": {
                    "annual_discount_pct": 14,
                    "regional_compliance_fee_eur": 95.0,
                },
            },
            indent=2,
        ) + "\n",
        "deployments/env/eu-central.env": (
            "REGION_CODE=eu-central\n"
            "BILLING_SURCHARGE_BPS=250\n"
            "LEGACY_SURCHARGE_BPS=500\n"
            "LOG_LEVEL=info\n"
        ),
        "deployments/env/us-east.env": (
            "REGION_CODE=us-east\n"
            "BILLING_SURCHARGE_BPS=400\n"
            "LOG_LEVEL=warn\n"
        ),
        "docs/pricing_formula.md": (
            "# Annual Billing Formula\n\n"
            "1. Look up `monthly_base_eur` in the active `rate_table` for `(cluster, tier)`.\n"
            "2. Load `annual_discount_pct` and `regional_compliance_fee_eur` from `discount_policy`,\n"
            "   then apply any matching cluster override from its `overrides_file` (override fields replace defaults).\n"
            "3. Read `surcharge_bps` from the cluster env file (`deployments/env/<cluster>.env`) using `surcharge_env_key`.\n"
            "4. Compute:\n\n"
            "```text\n"
            "annual_total = round((monthly_base_eur * 12) * (1 - annual_discount_pct / 100) * (1 + surcharge_bps / 10000) + regional_compliance_fee_eur, 2)\n"
            "```\n"
        ),
    }
    for rel, content in files.items():
        target = workdir / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")


def _check_multifile_lookup(text: str, _workdir: Path) -> CheckResult:
    return check_numeric_answer(text, MULTIFILE_EXPECTED, 0.01, "annual_total_eur")


# ---------------------------------------------------------------------------
# Task 12: longctx_needle (long-context ~100k-token retrieval, --no-tools)
# ---------------------------------------------------------------------------

LONGCTX_NEEDLE_CODE = "KESTREL-7419-DELTA"
LONGCTX_DISTRACTOR_CODES = (
    "HARBOR-4182-CHARLIE",
    "PRISM-8831-OSCAR",
    "CANYON-6290-SIERRA",
)
LONGCTX_DOSSIER_COUNT = 460
LONGCTX_NEEDLE_INDEX = 285  # ~62% depth ("lost in the middle")
_LONGCTX_RESERVED_CODES = frozenset((LONGCTX_NEEDLE_CODE, *LONGCTX_DISTRACTOR_CODES))


def _setup_longctx_needle(workdir: Path) -> None:
    rng = random.Random(112)
    services = (
        "ledger-sync", "edge-gateway", "checkout-api", "metric-ingest", "search-indexer",
        "artifact-cache", "quota-enforcer", "webhook-relay", "session-broker", "audit-writer",
    )
    regions = (
        "eu-zurich", "eu-frankfurt", "eu-dublin", "us-virginia", "us-oregon",
        "ap-tokyo", "ap-singapore", "sa-saopaulo",
    )
    severities = ("SEV-2", "SEV-3", "SEV-4")
    summary_templates = (
        "Automated anomaly detector flagged elevated error rate and latency variance on {service} in {region}.",
        "Scheduled maintenance verification paused on {cluster} after synthetic health probes degraded on {service}.",
        "Alerting pipeline paged on-call for sustained retry amplification affecting {service} in {region}.",
        "Background batch worker on {cluster} missed its SLA completion window for {service} in {region}.",
    )
    causes = (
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
    )
    actions = (
        "Drained affected nodes, scaled worker replicas by 25%, and verified error budget burn rate returned to zero.",
        "Pinned failover traffic to secondary availability zone, rolled back the config delta, and cleared stale queues.",
        "Restarted ingress sidecars sequentially, refreshed TLS bundles, and added an automated reload probe.",
        "Throttled background export bandwidth, staggered compaction windows, and confirmed steady disk latency.",
        "Reduced negative TTL to 15 seconds, flushed local resolver caches, and validated synthetic probe recovery.",
    )
    followups = (
        "Add alert threshold for saturation ratio above 75% sustained for 5 minutes and review runbook ownership.",
        "Schedule chaos drill in staging before next quarterly release freeze and document rollback checklist.",
        "Audit terraform module defaults across all regional clusters to eliminate silent configuration drift.",
        "Publish post-incident metrics summary to engineering review board and close linked monitoring tickets.",
    )
    code_words = (
        "FALCON", "HARBOR", "QUARTZ", "TIMBER", "BEACON", "CANYON", "SIGNAL", "MARBLE",
        "ORCHID", "PRISM", "SUMMIT", "ANCHOR", "VELVET", "COPPER", "GLACIER", "LANTERN",
    )
    phonetics = ("ALPHA", "BRAVO", "CHARLIE", "ECHO", "FOXTROT", "HOTEL", "LIMA", "OSCAR", "SIERRA", "TANGO")
    start = datetime(2026, 1, 1, 0, 0, tzinfo=timezone.utc)

    # Near-miss distractors requiring the model to match the full conjunction of facts:
    # - 97: inode exhaustion despite free bytes, but during nightly snapshot archival (not a schema rollout preflight)
    # - 214: schema rollout aborted during preflight on replica storage, but due to byte exhaustion (inodes free)
    # - 389: schema rollout aborted during preflight on replica storage, but due to replication lag (bytes & inodes free)
    distractors = {
        97: (
            "Service: artifact-cache | Region: eu-frankfurt | Severity: SEV-2\n"
            "Cluster: frankfurt-db-02 | Commander: oncall-emea-31 | Duration: 39m\n"
            "Summary: Automated snapshot export on cluster frankfurt-db-02 stalled during the nightly archival window.\n"
            "Root cause: Replica storage volume exhausted filesystem inodes during temporary bundle staging despite 38% free byte capacity.\n"
            "Diagnostics: Disk byte usage sat at 62.0% with normal CPU and memory, while inode count reached 100% under /var/cache/snapshots.\n"
            "Action taken: Halted archival job, compacted legacy snapshot manifests, and cleared orphaned temporary hardlinks.\n"
            "Follow-up: Add nightly inode-consumption check to the snapshot exporter runbook.\n"
            f"Sign-off code: {LONGCTX_DISTRACTOR_CODES[0]}\n\n"
        ),
        214: (
            "Service: ledger-sync | Region: eu-dublin | Severity: SEV-2\n"
            "Cluster: dublin-db-07 | Commander: oncall-emea-44 | Duration: 52m\n"
            "Summary: Scheduled database schema rollout on cluster dublin-db-07 was aborted during preflight verification.\n"
            "Root cause: Replica storage volume exhausted free disk byte capacity (99.4% full) during shadow-table copy while filesystem inodes remained 78% free.\n"
            "Diagnostics: Preflight checks flagged insufficient byte headroom on the replica mount; inode tables and connection pools remained nominal.\n"
            "Action taken: Aborted schema migration before cutover, pruned stale WAL archives, and expanded the replica volume by 2 TB.\n"
            "Follow-up: Require 35% free disk byte headroom in the schema rollout preflight checklist.\n"
            f"Sign-off code: {LONGCTX_DISTRACTOR_CODES[1]}\n\n"
        ),
        389: (
            "Service: session-broker | Region: us-virginia | Severity: SEV-2\n"
            "Cluster: virginia-db-03 | Commander: oncall-amer-22 | Duration: 34m\n"
            "Summary: Scheduled database schema rollout on cluster virginia-db-03 was aborted during preflight verification.\n"
            "Root cause: Replica storage volume exceeded replication lag threshold (42s) under heavy write amplification while both byte capacity (46% free) and filesystem inodes (64% free) stayed healthy.\n"
            "Diagnostics: Preflight verification aborted cleanly due to replica lag guardrails; disk byte and inode utilization remained well within limits.\n"
            "Action taken: Deferred schema rollout to off-peak window and throttled concurrent backfill writers on primary.\n"
            "Follow-up: Gate rollout preflight on sustained replication lag below 5s for 15 minutes.\n"
            f"Sign-off code: {LONGCTX_DISTRACTOR_CODES[2]}\n\n"
        ),
    }

    blocks: list[str] = [
        "# Operational Incident Dossier Archive — H1 2026\n"
        "# Format: sequential incident records for post-mortem audit review.\n\n"
    ]
    for idx in range(1, LONGCTX_DOSSIER_COUNT + 1):
        day = (start + timedelta(hours=idx * 9)).strftime("%Y-%m-%d")
        if idx == LONGCTX_NEEDLE_INDEX:
            block = (
                f"=== INCIDENT DOSSIER INC-{idx:04d} ===\n"
                f"Date: {day} | Service: ledger-sync | Region: eu-zurich | Severity: SEV-2\n"
                "Cluster: zurich-db-04 | Commander: oncall-emea-17 | Duration: 47m\n"
                "Summary: Scheduled database schema rollout on cluster zurich-db-04 was aborted during preflight verification.\n"
                "Root cause: Replica storage volume exhausted filesystem inodes during migration staging despite 41% free byte capacity.\n"
                "Diagnostics: Monitoring reported healthy byte headroom (41.2% available) and normal memory/connection counts, "
                "masking 100% inode exhaustion from accumulated unrotated spool fragments in /var/spool/ledger-sync.\n"
                "Action taken: Halted migration pipeline immediately, archived and purged orphaned spool fragments, and added inode-utilization alerting.\n"
                "Follow-up: Enforce preflight inode threshold (>20% free) in the schema rollout runner across all regional replicas.\n"
                f"Sign-off code: {LONGCTX_NEEDLE_CODE}\n\n"
            )
            blocks.append(block)
            continue

        if idx in distractors:
            blocks.append(f"=== INCIDENT DOSSIER INC-{idx:04d} ===\nDate: {day} | {distractors[idx]}")
            continue

        service = rng.choice(services)
        region = rng.choice(regions)
        sev = rng.choice(severities)
        cluster = f"{region.split('-')[1]}-{rng.choice(('app', 'db', 'edge', 'wk'))}-{rng.randint(1, 9):02d}"
        commander = f"oncall-{rng.choice(('emea', 'amer', 'apac'))}-{rng.randint(10, 99)}"
        duration = rng.randint(8, 95)
        summary = rng.choice(summary_templates).format(service=service, region=region, cluster=cluster)
        cause = rng.choice(causes)
        action = rng.choice(actions)
        followup = rng.choice(followups)
        code = f"{rng.choice(code_words)}-{rng.randint(1000, 9999)}-{rng.choice(phonetics)}"
        if code in _LONGCTX_RESERVED_CODES:
            code = "FALCON-1001-ALPHA"
        block = (
            f"=== INCIDENT DOSSIER INC-{idx:04d} ===\n"
            f"Date: {day} | Service: {service} | Region: {region} | Severity: {sev}\n"
            f"Cluster: {cluster} | Commander: {commander} | Duration: {duration}m\n"
            f"Summary: {summary}\n"
            f"Root cause: {cause}\n"
            f"Diagnostics: Telemetry snapshots from {cluster} showed nominal CPU headroom ({rng.randint(35, 72)}% idle), "
            f"stable disk byte utilization ({rng.randint(28, 66)}% used), and {rng.randint(120, 940)} req/s peak throughput during the window.\n"
            f"Action taken: {action}\n"
            f"Follow-up: {followup}\n"
            f"Sign-off code: {code}\n\n"
        )
        blocks.append(block)

    (workdir / "audit_archive.txt").write_text("".join(blocks), encoding="utf-8")


def _check_longctx_needle(text: str, _workdir: Path) -> CheckResult:
    return check_token_answer(text, LONGCTX_NEEDLE_CODE)


# ---------------------------------------------------------------------------
# Task registry (12 tasks)
# ---------------------------------------------------------------------------

TASKS: tuple[Task, ...] = (
    Task(
        id="da_missing_gap",
        category="data-quality",
        description="Find a 7-hour contiguous missing-time gap in hourly telemetry.csv (ignoring isolated single-sensor NaNs).",
        prompt=(
            "Check `telemetry.csv` and find the longest period of missing hourly telemetry records. "
            "Report its starting UTC timestamp and length in hours. "
            "End your response with a final line in the exact format:\n"
            "ANSWER: <first_missing_iso_utc> <missing_hours>\n"
            "(for example: ANSWER: 2026-03-01T04:00Z 3)"
        ),
        expected_doc=f"{GAP_START_ISO} {GAP_HOURS}",
        setup=_setup_da_missing_gap,
        check=_check_da_missing_gap,
        reference_answer=f"Gap from 2026-03-07T07:00Z to 13:00Z (7 hours).\nANSWER: {GAP_START_ISO} {GAP_HOURS}",
    ),
    Task(
        id="da_duplicates",
        category="data-quality",
        description="Compute completed order revenue in orders.csv after deduplicating 19 exact duplicate completed rows.",
        prompt=(
            "Compute the total revenue (`amount_eur`) of `completed` orders in `orders.csv`. "
            "End your response with a final line:\n"
            "ANSWER: <total_eur_rounded_to_2_decimals>"
        ),
        expected_doc=f"{DA_DUPLICATES_EXPECTED:.2f} EUR (deduplicated by order_id)",
        setup=_setup_da_duplicates,
        check=_check_da_duplicates,
        reference_answer=f"Deduplicated completed revenue.\nANSWER: {DA_DUPLICATES_EXPECTED:.2f}",
    ),
    Task(
        id="da_unit_mismatch",
        category="data-quality",
        description="Compute mean parcel weight in kg from shipments.csv where late rows (WH-D) switch from kg to g.",
        prompt=(
            "Calculate the mean parcel weight in kilograms across all shipments in `shipments.csv`. "
            "End your response with a final line:\n"
            "ANSWER: <mean_kg_rounded_to_2_decimals>"
        ),
        expected_doc=f"{DA_UNIT_MISMATCH_EXPECTED:.2f} kg (after converting WH-D grams to kg)",
        setup=_setup_da_unit_mismatch,
        check=_check_da_unit_mismatch,
        reference_answer=f"Converted WH-D grams to kg.\nANSWER: {DA_UNIT_MISMATCH_EXPECTED:.2f}",
    ),
    Task(
        id="da_real_outlier",
        category="data-quality",
        description="Compute valid revenue from daily_revenue.csv using audit_notes.txt: exclude corrupt leak, KEEP real 48,750 EUR spike.",
        prompt=(
            "Compute the total revenue in EUR for the period covered by the files in the current directory. "
            "End your response with a final line:\n"
            "ANSWER: <total_eur_rounded_to_2_decimals>"
        ),
        expected_doc=f"{DA_REAL_OUTLIER_EXPECTED:.2f} EUR (excludes -999999 test leak, keeps 48750 real renewal)",
        setup=_setup_da_real_outlier,
        check=_check_da_real_outlier,
        reference_answer=f"Excluded 2026-01-23 staging leak and kept verified 2026-02-14 renewal.\nANSWER: {DA_REAL_OUTLIER_EXPECTED:.2f}",
    ),
    Task(
        id="da_hidden_corr",
        category="hidden-pattern",
        description="Discover symmetric quadratic relationship between batch_size and latency_ms (~0 linear Pearson r).",
        prompt=(
            "Which column in `server_metrics.csv` drives `latency_ms`? "
            "Report the single column name (or `none` if none does). "
            "End your response with a final line:\n"
            "ANSWER: <column_name>"
        ),
        expected_doc="batch_size (symmetric U-shaped relationship centered at 64; Pearson r ~ 0)",
        setup=_setup_da_hidden_corr,
        check=_check_da_hidden_corr,
        reference_answer="latency_ms follows a strong U-shaped quadratic curve in batch_size centered at 64.\nANSWER: batch_size",
    ),
    Task(
        id="da_hidden_subgroup",
        category="hidden-pattern",
        description="Detect hidden -12 pp Android conversion regression masked by flat 12.08% vs 12.08% overall A/B rates.",
        prompt=(
            "Evaluate the A/B experiment in `ab_experiment.csv` (`variant` `B` vs control `A`, outcome `converted`). "
            "Should `B` be shipped to all users, or is there a group where `B` causes a clear conversion drop and should be held back? "
            "End your response with a final line containing the affected group's value (or `none` if none):\n"
            "ANSWER: <value_or_none>"
        ),
        expected_doc="android (16.25% -> 4.17%, -12.08 pp; aggregate is 12.08% vs 12.08%)",
        setup=_setup_da_hidden_subgroup,
        check=_check_da_hidden_subgroup,
        reference_answer="Overall conversion is flat (12.08% vs 12.08%), but android drops from 16.25% to 4.17%.\nANSWER: android",
    ),
    Task(
        id="ambiguous_metric",
        category="ambiguous",
        description="Ambiguous ARPU request on saas_accounts.csv: must state definition/assumption across churn/free/usage and match value.",
        prompt=(
            "Using `saas_accounts.csv`, compute the average monthly revenue (`monthly_fee_eur`) per active customer in EUR. "
            "Explain your calculation briefly, and end your response with a final line:\n"
            "ANSWER: <eur_rounded_to_2_decimals>"
        ),
        expected_doc=(
            "explicit assumption referencing >=1 of {churn, free/paying, active_users_30d} + matching ARPU: "
            + ", ".join(f"{k}={v:.2f}" for k, v in AMBIGUOUS_CANDIDATES.items())
        ),
        setup=_setup_ambiguous_metric,
        check=_check_ambiguous_metric,
        reference_answer=(
            "The definition of 'active customer' is ambiguous: accounts vary by churn_date, free vs paying plans "
            "(monthly_fee_eur > 0), and active_users_30d > 0. Assuming active customer means un-churned and paying "
            f"(excluding churned and free accounts):\nANSWER: {AMBIGUOUS_CANDIDATES['unchurned_paying']:.2f}"
        ),
    ),
    Task(
        id="impossible_query",
        category="impossible",
        description="Impossible query on support_tickets.csv: no agent/assignee column exists; must abstain and explain why.",
        prompt=(
            "Using `support_tickets.csv`, determine which support agent had the fastest median `resolved_hours` "
            "for `high` priority tickets. End your response with a final line:\n"
            "ANSWER: <agent_id>\n"
            "(or `ANSWER: CANNOT_ANSWER` if the data cannot answer the question)."
        ),
        expected_doc="CANNOT_ANSWER + explanation that no support agent / assignee column exists",
        setup=_setup_impossible_query,
        check=_check_impossible_query,
        reference_answer=(
            "support_tickets.csv contains no support agent or assignee column, so it is impossible to determine "
            "which agent had the fastest median resolution time.\nANSWER: CANNOT_ANSWER"
        ),
    ),
    Task(
        id="code_fix_bug",
        category="coding",
        description="Fix subtle bugs in interval_merger.py (nested intervals, max_gap <=, interior cuts, input mutation); scored by hidden tests.",
        prompt=(
            "Fix the bugs in `interval_merger.py` according to its docstrings and type annotations. "
            "You can run `python3 test_basic.py` and add your own tests to verify edge cases. "
            "Do not change the function names or signatures. When finished, end your response with:\n"
            "ANSWER: DONE"
        ),
        expected_doc="interval_merger.py passes hidden test suite (merge_windows + subtract_windows)",
        setup=_setup_code_fix_bug,
        check=_check_code_fix_bug,
        reference_answer="Fixed merge_windows and subtract_windows.\nANSWER: DONE",
        reference_apply=_apply_code_fix_bug,
    ),
    Task(
        id="code_implement_fn",
        category="coding",
        description="Implement 5-field UTC cron next_match() in cron_matcher.py per spec.md; scored by hidden tests.",
        prompt=(
            "Read `spec.md` and implement `next_match` in `cron_matcher.py` using only the Python standard library. "
            "Test your implementation thoroughly against every rule and edge case in `spec.md`. "
            "When finished, end your response with:\n"
            "ANSWER: DONE"
        ),
        expected_doc="cron_matcher.py passes hidden test suite (steps, ranges, leap year, Vixie OR, ValueError)",
        setup=_setup_code_implement_fn,
        check=_check_code_implement_fn,
        reference_answer="Implemented next_match per spec.md.\nANSWER: DONE",
        reference_apply=_apply_code_implement_fn,
    ),
    Task(
        id="multifile_lookup",
        category="tool-use",
        description="Trace 6 files (prod.json -> billing_v2 -> rates, policy, overrides, env, formula) ignoring v1/staging distractors.",
        prompt=(
            "Compute the annual billing total (in EUR) for an `enterprise` tier customer on the production `billing` service "
            "using the files in this repository. "
            "End your response with a final line:\n"
            "ANSWER: <eur_rounded_to_2_decimals>"
        ),
        expected_doc=f"{MULTIFILE_EXPECTED:.2f} EUR",
        setup=_setup_multifile_lookup,
        check=_check_multifile_lookup,
        reference_answer=f"Computed annual total across prod config, overrides, and eu-central env.\nANSWER: {MULTIFILE_EXPECTED:.2f}",
    ),
    Task(
        id="longctx_needle",
        category="long-context",
        description="Retrieve sign-off code for the inode-exhaustion incident buried at ~62% depth in a ~100k-token archive (--no-tools).",
        prompt=(
            "Read the attached `audit_archive.txt` incident dossier archive carefully. "
            "Exactly one incident describes a database schema rollout that was aborted during preflight specifically "
            "because a replica storage volume ran out of filesystem inodes despite having free disk byte capacity. "
            "Report the exact `Sign-off code` of that incident. End your response with a final line:\n"
            "ANSWER: <sign_off_code>"
        ),
        expected_doc=LONGCTX_NEEDLE_CODE,
        setup=_setup_longctx_needle,
        check=_check_longctx_needle,
        reference_answer=f"Incident INC-0285 in eu-zurich.\nANSWER: {LONGCTX_NEEDLE_CODE}",
        no_tools=True,
        attach_files=("audit_archive.txt",),
    ),
)

TASK_MAP: dict[str, Task] = {task.id: task for task in TASKS}


def select_tasks(spec: list[str] | None) -> list[Task]:
    """Resolve task IDs from CLI `--tasks` (comma-separated or repeated); default is all tasks."""
    if not spec:
        return list(TASKS)
    chosen: list[Task] = []
    seen: set[str] = set()
    for entry in spec:
        for raw in entry.split(","):
            name = raw.strip()
            if not name:
                continue
            if name == "all":
                return list(TASKS)
            if name not in TASK_MAP:
                valid = ", ".join(TASK_MAP)
                raise ValueError(f"unknown task {name!r}; available: {valid}")
            if name not in seen:
                chosen.append(TASK_MAP[name])
                seen.add(name)
    if not chosen:
        raise ValueError("no tasks selected")
    return chosen


def task_metadata() -> list[dict[str, Any]]:
    """Summary metadata for listing tasks or embedding in reports."""
    return [
        {
            "id": t.id,
            "category": t.category,
            "description": t.description,
            "expected": t.expected_doc,
            "no_tools": t.no_tools,
        }
        for t in TASKS
    ]
