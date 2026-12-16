#!/usr/bin/env python3
"""Pin freshness report: sources, comparison, cutoffs and the CLI, against a fake HTTP layer (no network)."""
from __future__ import annotations

import contextlib
import copy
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
    "pi-coding-agent": ("npm", "@earendil-works/pi-coding-agent"),
    "worktrunk": ("github", "max-sixty/worktrunk"),
}
# Pins the manifest no longer has since the harness CLIs, herdr, ruff and the agent toolbelt moved to the package lists
# (#171), kept as examples of the report's other cases: a GitHub release behind upstream (a rust-v tag, as Codex's), a
# vendor archive with no release index (as agy's), whose reason is reported, a GitHub release whose answer is not JSON,
# and a uv tool on PyPI behind upstream, with its resolution cutoff (as yamllint's).
EXAMPLES = {
    "example-github": {"pinned_version": "0.177.1", "installers": {"default": {"method": "archive-release", "urls": {
        "linux-x64": "https://github.com/example/tool/releases/download/rust-v0.177.1/tool-linux-x64.tar.gz"}}}},
    "example-vendor": {"pinned_version": "1.5.28", "installers": {"default": {"method": "archive-release", "urls": {
        "linux-x64": "https://storage.example.test/tool/1.5.28/tool_linux_x64.tar.gz"}}}},
    "example-json": {"pinned_version": "0.9.5", "installers": {"default": {"method": "archive-release", "urls": {
        "linux-x64": "https://github.com/example/json/releases/download/v0.9.5/json-linux-x86_64"}}}},
    "example-pypi": {"pinned_version": "1.38.0", "installers": {"default": {
        "method": "uv-tool", "package": "example-pypi==1.38.0", "python": "3.13",
        "exclude_newer": "2026-01-14T00:00:00Z"}}},
}


def with_examples(manifest: dict[str, object]) -> dict[str, object]:
    extended = copy.deepcopy(manifest)
    extended["dependencies"].update(copy.deepcopy(EXAMPLES))  # type: ignore[union-attr]
    return extended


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
    deps = with_examples(manifest)["dependencies"]  # type: ignore[index]
    names = [*EXPECTED_SOURCES, "example-github", "example-json", "example-pypi"]
    pin = {name: deps[name]["pinned_version"] for name in names}  # type: ignore[index]
    url = {name: upstream_source(name, deps[name]).url for name in names}  # type: ignore[index]
    return {
        url["example-github"]: {"tag_name": "rust-v999.0.0"},
        url["pi-coding-agent"]: {"latest": "0.0.1", "stable": pin["pi-coding-agent"]},
        url["example-json"]: b"not json",
        url["worktrunk"]: {"name": "no tag"},
        url["example-pypi"]: {"info": {"version": "999.0.0"}},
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
        npm = upstream_source("pi-coding-agent", manifest["dependencies"]["pi-coding-agent"]).url
        ensure(npm == "https://registry.npmjs.org/-/package/@earendil-works%2Fpi-coding-agent/dist-tags", f"npm url {npm}")
        # A GitHub release URL names its repository; a vendor archive has no known source, and says so.
        examples = with_examples(manifest)["dependencies"]
        github = upstream_source("example-github", examples["example-github"])
        ensure((github.kind, github.ident) == ("github", "example/tool"), f"github: {github}")
        vendor = upstream_source("example-vendor", examples["example-vendor"])
        ensure((vendor.kind, vendor.url) == ("none", None) and "no upstream release source" in vendor.ident,
               f"vendor: {vendor}")

    def test_report_is_read_only_one_request_per_source_and_errors_are_unknown(self) -> None:
        before = MANIFEST_PATH.read_bytes()
        manifest = with_examples(bootstrap.load_manifest(MANIFEST_PATH))
        fake = FakeHTTP(fixtures(manifest))
        with patch.object(bootstrap_pins.urllib.request, "urlopen", side_effect=AssertionError("network used")):
            reports = {report.name: report for report in build_report(manifest, opener=fake)}
        ensure(len(fake.calls) == len(set(fake.calls)) == len(EXPECTED_SOURCES) + 3, f"requests: {fake.calls}")
        expected = {"example-github": "behind", "example-vendor": "unknown", "example-json": "unknown",
                    "pi-coding-agent": "ahead", "worktrunk": "unknown", "example-pypi": "behind"}
        ensure({name: report.status for name, report in reports.items()} == expected,
               f"statuses: {({name: report.status for name, report in reports.items()})}")
        ensure(reports["example-github"].latest == "999.0.0" and reports["example-pypi"].latest == "999.0.0", "latest")
        ensure("JSONDecodeError" in str(reports["example-json"].error), f"bad json: {reports['example-json'].error}")
        ensure("tag_name" in str(reports["worktrunk"].error), f"missing field: {reports['worktrunk'].error}")
        ensure("no upstream release source" in str(reports["example-vendor"].error), "vendor reason")
        # Cutoffs are shown exactly as the manifest has them, never moved.
        pypi = manifest["dependencies"]["example-pypi"]["installers"]["default"]["exclude_newer"]
        pi = manifest["dependencies"]["pi-coding-agent"]["installers"]["default"]["before"]
        ensure(reports["example-pypi"].cutoff == {"flag": "uv --exclude-newer", "value": pypi}, "uv cutoff")
        ensure(reports["pi-coding-agent"].cutoff == {"flag": "npm --before", "value": pi}, "npm cutoff")
        ensure(reports["example-github"].cutoff is None, "no cutoff for archives")
        ensure(MANIFEST_PATH.read_bytes() == before, "the report changed the manifest")
        text = render_text(list(reports.values()))
        ensure(f"uv --exclude-newer {pypi}" in text and "2 of 6 pins behind upstream" in text, text)
        # A rate-limited GitHub answer is reported, not raised.
        worktrunk = upstream_source("worktrunk", manifest["dependencies"]["worktrunk"]).url
        limited = build_report(manifest, names=["worktrunk"], opener=FakeHTTP(
            {worktrunk: http_error(str(worktrunk), 403, {"X-RateLimit-Remaining": "0"})}))
        ensure([(report.status, report.error) for report in limited] == [("unknown", "HTTP 403 (rate limited)")],
               f"rate limit: {limited}")
        ensure("worktrunk: HTTP 403 (rate limited)" in render_text(limited), render_text(limited))

    def test_dependency_filter_and_unknown_names(self) -> None:
        manifest = with_examples(bootstrap.load_manifest(MANIFEST_PATH))
        fake = FakeHTTP(fixtures(manifest))
        reports = build_report(manifest, names=["example-pypi"], opener=fake)
        ensure([report.name for report in reports] == ["example-pypi"] and len(fake.calls) == 1, f"filter: {fake.calls}")
        try:
            build_report(manifest, names=["tmux"], opener=fake)
        except ValueError as error:
            ensure("tmux" in str(error), str(error))
        else:
            raise AssertionError("an unpinned name was accepted")

    def test_cli_reports_and_exits_zero_when_behind(self) -> None:
        manifest = bootstrap.load_manifest(MANIFEST_PATH)
        # The manifest's own pins (Pi's npm package, Worktrunk's release): Worktrunk's upstream has a newer release here.
        responses = fixtures(manifest)
        responses[upstream_source("worktrunk", manifest["dependencies"]["worktrunk"]).url] = {"tag_name": "v999.0.0"}
        code, output = run_cli(["pins", "--json"], FakeHTTP(responses))
        pins = {entry["name"]: entry for entry in json.loads(output)["pins"]}
        ensure(code == 0 and pins["worktrunk"]["status"] == "behind", f"json: {code} {output[:200]}")
        ensure(pins["pi-coding-agent"]["source"] == {
            "kind": "npm", "ident": "@earendil-works/pi-coding-agent",
            "url": "https://registry.npmjs.org/-/package/@earendil-works%2Fpi-coding-agent/dist-tags"},
               f"source: {pins['pi-coding-agent']['source']}")
        code, output = run_cli(["pins", "--dependencies", "pi-coding-agent,worktrunk"], FakeHTTP(responses))
        lines = output.splitlines()
        ensure(code == 0 and lines[0].split() == ["dependency", "pinned", "latest", "status", "source", "cutoff"], output)
        ensure([line.split()[0] for line in lines[1:3]] == ["pi-coding-agent", "worktrunk"], output)
        code, output = run_cli(["pins"], FakeHTTP({}))
        ensure(code == 0 and "0 of 2 pins behind upstream" in output and "network error" in output, output)


if __name__ == "__main__":
    unittest.main()
