#!/usr/bin/env python3
"""Pin freshness report: sources, comparison, cutoffs and the CLI, against a fake HTTP layer (no network)."""
from __future__ import annotations

import contextlib
import email.message
import io
import json
import urllib.error
from pathlib import Path
from unittest.mock import patch

import bootstrap
import bootstrap_pins
import unittest
from bootstrap_pins import build_report, compare, normalize_tag, render_text, upstream_source, version_key

REPO_ROOT = Path(__file__).resolve().parents[2]
MANIFEST_PATH = REPO_ROOT / "installer/manifest.toml"
EXPECTED_SOURCES = {
    "codex-cli": ("github", "openai/codex"),
    "claude-code": ("npm", "@anthropic-ai/claude-code"),
    "antigravity-cli": ("none", None),
    "pi-coding-agent": ("npm", "@earendil-works/pi-coding-agent"),
    "herdr": ("github", "herdrdev/herdr"),
    "worktrunk": ("github", "max-sixty/worktrunk"),
    "rex": ("superlogical", "rex/stable"),
    "ruff": ("pypi", "ruff"),
    "yamllint": ("pypi", "yamllint"),
}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def http_error(url: str, code: int, headers: dict[str, str] | None = None) -> urllib.error.HTTPError:
    message = email.message.Message()
    for key, value in (headers or {}).items():
        message[key] = value
    return urllib.error.HTTPError(url, code, "error", message, None)


class FakeHTTP:
    """Recorded responses keyed by URL; anything else fails the way an unreachable host would."""

    def __init__(self, responses: dict[str, object]) -> None:
        self.responses = responses
        self.calls: list[str] = []

    def __call__(self, url: str) -> bytes:
        self.calls.append(url)
        response = self.responses.get(url)
        if isinstance(response, Exception):
            raise response
        if response is None:
            raise urllib.error.URLError("no fixture")
        return response if isinstance(response, bytes) else json.dumps(response).encode()


def fixtures(manifest: dict[str, object]) -> dict[str, object]:
    """Upstream answers: some pins current, some behind, one ahead, some malformed (a rate limit: rate_limited)."""
    deps = manifest["dependencies"]  # type: ignore[index]
    pin = {name: deps[name]["pinned_version"] for name in EXPECTED_SOURCES}  # type: ignore[index]
    url = {name: upstream_source(name, deps[name]).url for name in EXPECTED_SOURCES}  # type: ignore[index]
    return {
        url["codex-cli"]: {"tag_name": "rust-v999.0.0"},
        url["claude-code"]: {"latest": pin["claude-code"], "stable": "0.0.1"},
        url["pi-coding-agent"]: {"latest": "0.0.1"},
        url["herdr"]: b"not json",
        url["worktrunk"]: {"name": "no tag"},
        url["rex"]: {"product": "rex", "channel": "stable", "version": pin["rex"]},  # Rex's release index
        url["ruff"]: {"info": {"version": pin["ruff"]}},
        url["yamllint"]: {"info": {"version": "999.0.0"}},
    }


def run_cli(argv: list[str], fake: FakeHTTP) -> tuple[int, str]:
    output = io.StringIO()
    with (patch.object(bootstrap_pins, "default_opener", fake),
          patch.object(bootstrap_pins.urllib.request, "urlopen", side_effect=AssertionError("network used")),
          contextlib.redirect_stdout(output)):
        code = bootstrap.main(argv)
    return code, output.getvalue()


class BootstrapPinsTests(unittest.TestCase):
    def test_versions_compare_with_pre_releases(self) -> None:
        ensure(normalize_tag("rust-v0.172.0") == "0.172.0" and normalize_tag("v4.3.2") == "4.3.2", "tag prefixes")
        ordered = ["1.0.0a1", "1.0.0b3", "1.0.0b4", "1.0.0rc1", "1.0.0", "1.0.1", "1.10.0"]
        keys = [version_key(value) for value in ordered]
        ensure(all(keys) and keys == sorted(keys), f"version order broken: {keys}")  # type: ignore[type-var]
        ensure(compare("1.0.0b3", "1.0.0b4") == "behind", "beta behind")
        ensure(compare("2.1.332", "2.1.332") == "current" and compare("1.2", "1.2.0") == "current", "current")
        ensure(compare("4.3.2", "3.20.1") == "ahead", "ahead")
        ensure(compare("1.0.0", "nightly") == "differs" and compare("1.0.0", None) == "unknown", "differs/unknown")

    def test_every_pin_has_its_upstream_source(self) -> None:
        manifest = bootstrap.load_manifest(MANIFEST_PATH)
        pinned = bootstrap_pins.pinned_dependencies(manifest)
        ensure(set(pinned) == set(EXPECTED_SOURCES),
               f"pinned dependencies changed: add their upstream to EXPECTED_SOURCES: {sorted(set(pinned) ^ set(EXPECTED_SOURCES))}")
        for name, (kind, ident) in EXPECTED_SOURCES.items():
            source = upstream_source(name, manifest["dependencies"][name])
            ensure(source.kind == kind and (ident is None or source.ident == ident), f"{name}: {source}")
            ensure((source.url is None) == (kind == "none"), f"{name}: url {source.url}")
            if source.url:
                ensure(source.url.startswith("https://"), f"{name}: {source.url}")
        # An override names a pin the manifest still has (a removed one leaves with its pin).
        stale = set(bootstrap_pins.UPSTREAM_OVERRIDES) - set(pinned)
        ensure(not stale, f"UPSTREAM_OVERRIDES names no pinned dependency: {sorted(stale)}")
        npm = upstream_source("claude-code", manifest["dependencies"]["claude-code"]).url
        ensure(npm == "https://registry.npmjs.org/-/package/@anthropic-ai%2Fclaude-code/dist-tags", f"npm url {npm}")

    def test_report_is_read_only_one_request_per_source_and_errors_are_unknown(self) -> None:
        before = MANIFEST_PATH.read_bytes()
        manifest = bootstrap.load_manifest(MANIFEST_PATH)
        fake = FakeHTTP(fixtures(manifest))
        with patch.object(bootstrap_pins.urllib.request, "urlopen", side_effect=AssertionError("network used")):
            reports = {report.name: report for report in build_report(manifest, opener=fake)}
        ensure(len(fake.calls) == len(set(fake.calls)) == len(EXPECTED_SOURCES) - 1, f"requests: {fake.calls}")
        expected = {"codex-cli": "behind", "claude-code": "current", "antigravity-cli": "unknown",
                    "pi-coding-agent": "ahead", "herdr": "unknown", "worktrunk": "unknown", "rex": "current",
                    "ruff": "current", "yamllint": "behind"}
        ensure({name: report.status for name, report in reports.items()} == expected,
               f"statuses: {({name: report.status for name, report in reports.items()})}")
        ensure(reports["codex-cli"].latest == "999.0.0" and reports["yamllint"].latest == "999.0.0", "latest")
        rex = manifest["dependencies"]["rex"]["pinned_version"]
        ensure(reports["rex"].latest == rex and reports["rex"].error is None, f"superlogical: {reports['rex']}")
        ensure("JSONDecodeError" in str(reports["herdr"].error), f"bad json: {reports['herdr'].error}")
        ensure("tag_name" in str(reports["worktrunk"].error), f"missing field: {reports['worktrunk'].error}")
        ensure("no public release index" in str(reports["antigravity-cli"].error), "antigravity reason")
        # Cutoffs are shown exactly as the manifest has them, never moved.
        yamllint = manifest["dependencies"]["yamllint"]["installers"]["default"]["exclude_newer"]
        pi = manifest["dependencies"]["pi-coding-agent"]["installers"]["default"]["before"]
        ensure(reports["yamllint"].cutoff == {"flag": "uv --exclude-newer", "value": yamllint}, "uv cutoff")
        ensure(reports["pi-coding-agent"].cutoff == {"flag": "npm --before", "value": pi}, "npm cutoff")
        ruff = manifest["dependencies"]["ruff"]["installers"]["default"]["exclude_newer"]
        ensure(reports["ruff"].cutoff == {"flag": "uv --exclude-newer", "value": ruff}, "ruff uv cutoff")
        ensure(reports["herdr"].cutoff is None, "no cutoff for archives")
        ensure(MANIFEST_PATH.read_bytes() == before, "the report changed the manifest")
        text = render_text(list(reports.values()))
        ensure(f"uv --exclude-newer {yamllint}" in text and "2 of 9 pins behind upstream" in text, text)
        # A rate-limited GitHub answer is reported, not raised.
        worktrunk = upstream_source("worktrunk", manifest["dependencies"]["worktrunk"]).url
        limited = build_report(manifest, names=["worktrunk"], opener=FakeHTTP(
            {worktrunk: http_error(str(worktrunk), 403, {"X-RateLimit-Remaining": "0"})}))
        ensure([(report.status, report.error) for report in limited] == [("unknown", "HTTP 403 (rate limited)")],
               f"rate limit: {limited}")
        ensure("worktrunk: HTTP 403 (rate limited)" in render_text(limited), render_text(limited))

    def test_dependency_filter_and_unknown_names(self) -> None:
        manifest = bootstrap.load_manifest(MANIFEST_PATH)
        fake = FakeHTTP(fixtures(manifest))
        reports = build_report(manifest, names=["yamllint"], opener=fake)
        ensure([report.name for report in reports] == ["yamllint"] and len(fake.calls) == 1, f"filter: {fake.calls}")
        try:
            build_report(manifest, names=["tmux"], opener=fake)
        except ValueError as error:
            ensure("tmux" in str(error), str(error))
        else:
            raise AssertionError("an unpinned name was accepted")

    def test_cli_reports_and_exits_zero_when_behind(self) -> None:
        manifest = bootstrap.load_manifest(MANIFEST_PATH)
        code, output = run_cli(["pins", "--json"], FakeHTTP(fixtures(manifest)))
        pins = {entry["name"]: entry for entry in json.loads(output)["pins"]}
        ensure(code == 0 and pins["codex-cli"]["status"] == "behind", f"json: {code} {output[:200]}")
        ensure(pins["claude-code"]["source"] == {"kind": "npm", "ident": "@anthropic-ai/claude-code",
                                                 "url": "https://registry.npmjs.org/-/package/@anthropic-ai%2Fclaude-code/dist-tags"},
               f"source: {pins['claude-code']['source']}")
        code, output = run_cli(["pins", "--dependencies", "ruff,yamllint"], FakeHTTP(fixtures(manifest)))
        lines = output.splitlines()
        ensure(code == 0 and lines[0].split() == ["dependency", "pinned", "latest", "status", "source", "cutoff"], output)
        ensure([line.split()[0] for line in lines[1:3]] == ["ruff", "yamllint"], output)
        code, output = run_cli(["pins"], FakeHTTP({}))
        ensure(code == 0 and "0 of 9 pins behind upstream" in output and "network error" in output, output)


if __name__ == "__main__":
    unittest.main()
