#!/usr/bin/env python3
"""GPU kit bench: the profile checks against the running instance's OpenAI-compatible endpoint (the tunnel).

usage: bench.py --url URL --model SERVED --out DIR [--kit KIT] [--profile P] [--runtime R] [--runtime-kind K]
                [--instance ID] [--dph PRICE] [--snapshot FILE] [--snapshot-note TEXT]
                     [--prefill FILE...] [--json]

Tests: a short reasoning answer (correctness, first token, tok/s), decode with thinking off, one tool call, and
prefill of a long prompt, cold then cached. Token counts and speeds come from the server when it reports them
(llama.cpp `timings`, the OpenAI `usage` that vLLM returns), else from the client's clock. The launcher passes
an optional server snapshot (nvidia-smi and cgroup limits read over the kit's SSH). One JSON report with stable
keys is saved under DIR and printed (--json) or summarized. Standard library only; it sends no credentials and
prints no prompt file contents (only name, size and hash). Exit 0 when every test passes, 1 otherwise.
Provider-neutral (the generic layer, tools/gpu/lib): KIT is the launcher that runs it (vast-llm, azure-llm), named in
its messages; VAST_LLM_BENCH_TIMEOUT keeps its name for every kit.
"""
from __future__ import annotations

import argparse
import hashlib
import http.client
import json
import os
import random
import re
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

SCHEMA = 1
TIMEOUT = float(os.environ.get("VAST_LLM_BENCH_TIMEOUT") or 900)  # seconds per request: cold 128k prefills are slow
# The tunnel is loopback: never route it through a proxy from the environment.
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
# A failed request fails its test, not the bench: refused, reset, cut short, timed out or not JSON.
DEFAULT_KIT = "vast-llm"  # the launcher named in messages without --kit
KIT = DEFAULT_KIT  # this run's launcher (--kit), set by every main()
ERRORS = (OSError, ValueError, KeyError, http.client.HTTPException)

REASONING_PROMPT = ("A train leaves at 14:35 and arrives at 17:10 on the same day. How many minutes does the trip "
                    "take? Give the final answer as a bare number on the last line.")
REASONING_ANSWER = 155
DECODE_PROMPT = "In about 250 words of plain prose (no lists, no headings), explain how a lighthouse works."
TOOL_PROMPT = "What is the weather in Paris right now? Use the tool."
TOOL = {"type": "function", "function": {
    "name": "get_weather", "description": "Current weather for a city.",
    "parameters": {"type": "object", "properties": {"city": {"type": "string"},
                                                    "unit": {"type": "string", "enum": ["celsius", "fahrenheit"]}},
                   "required": ["city"]}}}
WORDS = ("river stone window market lantern harbor garden engine signal winter copper meadow letter bridge forest "
         "station ladder candle orbit valley thunder pocket mirror island canvas compass orchard tunnel glacier "
         "feather anchor circuit desert ribbon falcon marble harvest beacon cellar quarry velvet saddle prism kettle "
         "meteor walnut trumpet lagoon spiral basket").split()

# Every test's keys, always present (null when unknown or not reached), so two reports compare key by key.
STREAM_KEYS = ("pass", "error", "wall_s", "ttft_s", "tok_s", "completion_tokens", "prompt_tokens", "content_chars",
               "reasoning_chars", "finish_reason", "source")
PREFILL_RUN_KEYS = ("error", "wall_s", "prompt_tokens", "processed_tokens", "cached_tokens", "prompt_ms", "prompt_tok_s",
                    "source")


def blank(keys: tuple[str, ...]) -> dict[str, Any]:
    return dict.fromkeys(keys)


def now_iso() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="seconds")


class Endpoint:
    """POST JSON / read SSE from an OpenAI-compatible server; no Authorization header (loopback tunnel)."""

    def __init__(self, url: str, timeout: float = TIMEOUT) -> None:
        self.url = url.rstrip("/")
        self.timeout = timeout

    def request(self, path: str, body: dict[str, Any] | None = None) -> Any:
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.url + path, data=data, headers={"Content-Type": "application/json"})
        return OPENER.open(req, timeout=self.timeout)

    def health(self) -> None:
        root = self.url[:-3] if self.url.endswith("/v1") else self.url
        try:
            with OPENER.open(root + "/health", timeout=10) as response:
                if response.status != 200:
                    raise OSError(f"HTTP {response.status}")
        except (OSError, urllib.error.URLError) as error:
            raise SystemExit(f"[{KIT}] bench: the server does not answer on {root} ({reason(error)}): "
                             f"{KIT} status, {KIT} tunnel") from None

    def post(self, body: dict[str, Any]) -> tuple[dict[str, Any], float]:
        start = time.monotonic()
        with self.request("/chat/completions", body) as response:
            return json.load(response), time.monotonic() - start

    def stream(self, body: dict[str, Any]) -> dict[str, Any]:
        """Stream a chat completion; returns texts, first-token and end times, the last usage and timings."""
        out: dict[str, Any] = {"content": "", "reasoning": "", "chunks": 0, "first": None, "usage": None,
                               "timings": None, "finish_reason": None}
        start = time.monotonic()
        with self.request("/chat/completions", {**body, "stream": True, "stream_options": {"include_usage": True}}) as r:
            for raw in r:
                line = raw.decode("utf-8", "replace").strip()
                if not line.startswith("data:"):
                    continue
                payload = line[5:].strip()
                if payload == "[DONE]":
                    break
                chunk = json.loads(payload)
                out["usage"] = chunk.get("usage") or out["usage"]
                out["timings"] = chunk.get("timings") or out["timings"]
                for choice in chunk.get("choices") or []:
                    delta = choice.get("delta") or {}
                    text = delta.get("content") or ""
                    thought = delta.get("reasoning_content") or delta.get("reasoning") or ""
                    if (text or thought) and out["first"] is None:
                        out["first"] = time.monotonic() - start
                    if text or thought:
                        out["chunks"] += 1
                    out["content"] += text
                    out["reasoning"] += thought
                    out["finish_reason"] = choice.get("finish_reason") or out["finish_reason"]
        out["wall"] = time.monotonic() - start
        return out


def reason(error: BaseException) -> str:
    if isinstance(error, urllib.error.HTTPError):
        try:
            body = error.read().decode("utf-8", "replace")
        except OSError:
            body = ""
        return f"HTTP {error.code}: {' '.join(body.split())[:200]}"
    if isinstance(error, urllib.error.URLError):
        return str(error.reason)
    return f"{type(error).__name__}: {error}"


def message(prompt: str, model: str, thinking: bool, max_tokens: int, **extra: Any) -> dict[str, Any]:
    # enable_thinking is the switch of the Qwen, GLM and DeepSeek templates on both llama.cpp (--jinja) and vLLM.
    return {"model": model, "messages": [{"role": "user", "content": prompt}], "max_tokens": max_tokens,
            "chat_template_kwargs": {"enable_thinking": thinking}, **extra}


def stream_metrics(result: dict[str, Any]) -> dict[str, Any]:
    timings, usage = result["timings"] or {}, result["usage"] or {}
    metrics = blank(STREAM_KEYS)
    metrics.update(wall_s=round(result["wall"], 3), content_chars=len(result["content"]),
                   reasoning_chars=len(result["reasoning"]), finish_reason=result["finish_reason"])
    metrics["ttft_s"] = None if result["first"] is None else round(result["first"], 3)
    if timings.get("predicted_n"):
        metrics.update(completion_tokens=timings["predicted_n"], tok_s=round(timings.get("predicted_per_second") or 0, 2),
                       prompt_tokens=(timings.get("prompt_n") or 0) + (timings.get("cache_n") or 0), source="server")
        return metrics
    tokens, source = (usage.get("completion_tokens"), "usage") if usage.get("completion_tokens") else (result["chunks"], "chunks")
    metrics.update(completion_tokens=tokens, prompt_tokens=usage.get("prompt_tokens"), source=source)
    decode = result["wall"] - (result["first"] or 0)
    if tokens and decode > 0:
        metrics["tok_s"] = round(tokens / decode, 2)
    return metrics


def last_number(text: str) -> int | None:
    numbers = re.findall(r"-?\d+", text.replace(",", ""))
    return int(numbers[-1]) if numbers else None


def test_reasoning(api: Endpoint, model: str) -> dict[str, Any]:
    test = {**blank(STREAM_KEYS), "answer": None, "answer_ok": False}
    try:
        result = api.stream(message(REASONING_PROMPT, model, True, 4096))
        test.update(stream_metrics(result))
        test["answer"] = last_number(result["content"])
        test["answer_ok"] = test["answer"] == REASONING_ANSWER
        test["pass"] = test["answer_ok"]
    except ERRORS as error:
        test.update(error=reason(error), answer_ok=False)
    test["pass"] = bool(test["pass"])
    return test


def test_decode(api: Endpoint, model: str) -> dict[str, Any]:
    test = {**blank(STREAM_KEYS), "thinking_off": None}
    try:
        test.update(stream_metrics(api.stream(message(DECODE_PROMPT, model, False, 512))))
        test["thinking_off"] = test["reasoning_chars"] == 0
        test["pass"] = bool(test["thinking_off"] and test["content_chars"] and (test["completion_tokens"] or 0) >= 32)
    except ERRORS as error:
        test["error"] = reason(error)
    test["pass"] = bool(test["pass"])
    return test


def test_tool_call(api: Endpoint, model: str) -> dict[str, Any]:
    test: dict[str, Any] = {"pass": False, "error": None, "wall_s": None, "name": None, "arguments": None,
                            "finish_reason": None}
    try:
        body, wall = api.post(message(TOOL_PROMPT, model, False, 1024, tools=[TOOL], tool_choice="auto"))
        choice = (body.get("choices") or [{}])[0]
        calls = (choice.get("message") or {}).get("tool_calls") or []
        test.update(wall_s=round(wall, 3), finish_reason=choice.get("finish_reason"))
        if calls:
            function = calls[0].get("function") or {}
            test["name"] = function.get("name")
            try:
                test["arguments"] = json.loads(function.get("arguments") or "{}")
            except ValueError:
                test["arguments"] = function.get("arguments")
        city = test["arguments"].get("city", "") if isinstance(test["arguments"], dict) else ""
        test["pass"] = test["name"] == "get_weather" and "paris" in str(city).lower()
    except ERRORS as error:
        test["error"] = reason(error)
    return test


def synthetic_text(words: int = 10_000) -> str:
    """Deterministic filler (~13k tokens): the same text every run, so runs compare."""
    rng = random.Random(160)
    sentences = []
    while words > 0:
        n = rng.randint(8, 18)
        sentences.append(" ".join(rng.choice(WORDS) for _ in range(n)).capitalize() + ".")
        words -= n
    return " ".join(sentences)


def prefill_run(api: Endpoint, model: str, prompt: str) -> dict[str, Any]:
    run = blank(PREFILL_RUN_KEYS)
    try:
        body, wall = api.post(message(prompt, model, False, 8))
    except ERRORS as error:
        run["error"] = reason(error)
        return run
    timings, usage = body.get("timings") or {}, body.get("usage") or {}
    run["wall_s"] = round(wall, 3)
    if timings.get("prompt_n") is not None:  # llama.cpp: prompt_n tokens processed now, cache_n reused
        run.update(processed_tokens=timings["prompt_n"], cached_tokens=timings.get("cache_n") or 0,
                   prompt_tokens=timings["prompt_n"] + (timings.get("cache_n") or 0),
                   prompt_ms=round(timings.get("prompt_ms") or 0, 1),
                   prompt_tok_s=round(timings.get("prompt_per_second") or 0, 1), source="server")
        return run
    cached = (usage.get("prompt_tokens_details") or {}).get("cached_tokens")
    run.update(prompt_tokens=usage.get("prompt_tokens"), cached_tokens=cached, source="usage" if usage else "client")
    if usage.get("prompt_tokens") is not None and cached is not None:
        run["processed_tokens"] = usage["prompt_tokens"] - cached
    if usage.get("prompt_tokens") and wall > 0:  # a one-token answer: wall time is about the prefill
        run["prompt_tok_s"] = round(usage["prompt_tokens"] / wall, 1)
    return run


def test_prefill(api: Endpoint, model: str, label: str, text: str, nonce: str) -> dict[str, Any]:
    data = text.encode()
    test: dict[str, Any] = {"pass": False, "source": label, "bytes": len(data),
                            "sha256": hashlib.sha256(data).hexdigest()[:16], "cold": None, "cached": None,
                            "speedup": None, "cache_hit": None}
    # The nonce first: a prompt prefilled by an earlier bench is cold again; the second call repeats it exactly.
    prompt = f"Bench run {nonce}. Read the text, then reply with the single word OK.\n\n{text}\n\nReply with OK."
    test["cold"] = prefill_run(api, model, prompt)
    if test["cold"]["error"] is None:
        test["cached"] = prefill_run(api, model, prompt)
    cold, cached = test["cold"], test["cached"] or {}
    if cold.get("wall_s") and cached.get("wall_s"):
        test["speedup"] = round(cold["wall_s"] / cached["wall_s"], 2)
        known = cached.get("cached_tokens")
        test["cache_hit"] = bool(known) if known is not None else test["speedup"] >= 1.5
        test["pass"] = bool(test["cache_hit"] and cold.get("prompt_tokens") != 0)
    return test


def parse_snapshot(text: str) -> dict[str, Any] | None:
    """nvidia-smi CSV (index, name, memory used/total MiB, PCIe gen and width current/max), then `--- cpu.max`,
    `--- memory.max` and `--- meminfo` sections, as the launcher's SSH command prints them."""
    sections: dict[str, list[str]] = {"gpus": []}
    current = "gpus"
    for line in text.splitlines():
        if line.startswith("--- "):
            current = line[4:].strip()
            sections[current] = []
        elif line.strip():
            sections.setdefault(current, []).append(line.strip())
    gpus = []
    for line in sections["gpus"]:
        cells = [cell.strip() for cell in line.split(",")]
        if len(cells) != 8 or not cells[0].isdigit():
            continue
        number = lambda v: int(v) if v.isdigit() else None  # noqa: E731 - "[N/A]" stays null
        gpus.append({"index": int(cells[0]), "name": cells[1], "memory_used_mib": number(cells[2]),
                     "memory_total_mib": number(cells[3]), "pcie_gen": number(cells[4]), "pcie_gen_max": number(cells[5]),
                     "pcie_width": number(cells[6]), "pcie_width_max": number(cells[7])})
    quota = None
    cpu = (sections.get("cpu.max") or [""])[0].split()
    if len(cpu) == 2 and cpu[0].isdigit() and cpu[1].isdigit() and int(cpu[1]):
        quota = round(int(cpu[0]) / int(cpu[1]), 2)
    limit = (sections.get("memory.max") or [""])[0]
    meminfo = re.search(r"MemTotal:\s+(\d+)\s*kB", " ".join(sections.get("meminfo") or []))
    snapshot = {"gpus": gpus, "cpu_quota_cores": quota,
                "memory_limit_gb": round(int(limit) / 1e9, 1) if limit.isdigit() else None,
                "host_memory_gb": round(int(meminfo.group(1)) * 1024 / 1e9, 1) if meminfo else None}
    return snapshot if gpus or quota or snapshot["memory_limit_gb"] or snapshot["host_memory_gb"] else None


def save(report: dict[str, Any], out: Path) -> Path:
    out.mkdir(parents=True, exist_ok=True)
    out.chmod(0o700)
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    path, n = out / f"{stamp}.json", 1
    while path.exists():
        n += 1
        path = out / f"{stamp}-{n}.json"
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as handle:
        handle.write(json.dumps(report, indent=2) + "\n")
    return path


def fmt(value: Any, spec: str = "", unit: str = "") -> str:
    return "?" if value is None else f"{value:{spec}}{unit}"


def summary(report: dict[str, Any], path: Path) -> str:
    t = report["tests"]
    mark = lambda test: "PASS" if test["pass"] else "FAIL"  # noqa: E731
    r, d, c = t["reasoning"], t["decode"], t["tool_call"]
    lines = [f"[{KIT}] bench {report['profile']} ({report['model']}, {report['runtime']}) on {report['endpoint']}",
             f"reasoning  {mark(r)}  answer {fmt(r['answer'])} (expected {REASONING_ANSWER}), first token "
             f"{fmt(r['ttft_s'], '.2f', ' s')}, {fmt(r['tok_s'], '.1f')} tok/s ({r['source']})"
             + (f"  error: {r['error']}" if r["error"] else ""),
             f"decode     {mark(d)}  {fmt(d['completion_tokens'])} tokens, {fmt(d['tok_s'], '.1f')} tok/s, "
             f"thinking off: {fmt(d['thinking_off'])}" + (f"  error: {d['error']}" if d["error"] else ""),
             f"tool_call  {mark(c)}  {fmt(c['name'])} {json.dumps(c['arguments'])} in {fmt(c['wall_s'], '.2f', ' s')}"
             + (f"  error: {c['error']}" if c["error"] else "")]
    for p in t["prefill"]:
        cold, cached = p["cold"] or {}, p["cached"] or {}
        lines.append(f"prefill    {'PASS' if p['pass'] else 'FAIL'}  {p['source']}: {fmt(cold.get('prompt_tokens'))} tok, "
                     f"cold {fmt(cold.get('wall_s'), '.1f', ' s')} ({fmt(cold.get('prompt_tok_s'), '.0f')} tok/s), "
                     f"cached {fmt(cached.get('wall_s'), '.1f', ' s')} (reused {fmt(cached.get('cached_tokens'))} tok, "
                     f"x{fmt(p['speedup'])})" + (f"  error: {cold['error'] or cached.get('error')}"
                                                 if cold.get("error") or cached.get("error") else ""))
    server = report["server"]
    if server:
        used = sum(g["memory_used_mib"] or 0 for g in server["gpus"]) / 1024
        total = sum(g["memory_total_mib"] or 0 for g in server["gpus"]) / 1024
        links = sorted({f"gen{g['pcie_gen']}/{g['pcie_gen_max']} x{g['pcie_width']}/{g['pcie_width_max']}" for g in server["gpus"]})
        lines.append(f"server     {len(server['gpus'])} GPU, VRAM {used:.1f}/{total:.1f} GiB, PCIe {', '.join(links) or '?'}, "
                     f"CPU quota {fmt(server['cpu_quota_cores'])}, RAM limit {fmt(server['memory_limit_gb'], '', ' GB')}"
                     f" (host {fmt(server['host_memory_gb'], '', ' GB')})")
    else:
        lines.append(f"server     not collected: {report['server_note'] or 'no snapshot'}")
    lines.append(f"{'all tests passed' if report['pass'] else 'some tests failed'}; report: {path}")
    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    global KIT
    argv = sys.argv[1:] if argv is None else argv
    # The launcher names the usage too (--kit K or --kit=K), so it is read before the parser that prints it.
    early = argparse.ArgumentParser(add_help=False)
    early.add_argument("--kit", nargs="?", const=DEFAULT_KIT, default=DEFAULT_KIT)  # a missing value: the parser says
    named = early.parse_known_args(argv)[0].kit
    parser = argparse.ArgumentParser(prog=f"{named} bench", description=__doc__.split("\n\n")[0])
    parser.add_argument("--kit", default=DEFAULT_KIT, help="the launcher running the bench, named in messages (vast-llm)")
    parser.add_argument("--url", required=True)
    parser.add_argument("--model", required=True)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--profile", default="")
    parser.add_argument("--runtime", default="")
    parser.add_argument("--runtime-kind", default="")
    parser.add_argument("--instance", default="")
    parser.add_argument("--dph", default="")
    parser.add_argument("--snapshot", type=Path)
    parser.add_argument("--snapshot-note", default="")
    parser.add_argument("--prefill", nargs="+", action="extend", default=[], metavar="FILE",
                        help="long prompts to prefill, cold then cached (default: a built-in ~13k-token text)")
    parser.add_argument("--json", action="store_true", help="print the whole JSON report instead of a summary")
    args = parser.parse_args(argv)
    KIT = args.kit
    sources = []
    for name in args.prefill:
        try:
            sources.append((Path(name).name, Path(name).read_text(encoding="utf-8", errors="replace")))
        except OSError as error:
            parser.error(f"--prefill {name}: {error.strerror or error}")
    sources = sources or [("synthetic", synthetic_text())]

    api = Endpoint(args.url)
    api.health()
    snapshot_text = ""
    if args.snapshot:
        try:
            snapshot_text = args.snapshot.read_text(errors="replace")
        except OSError:
            snapshot_text = ""
    server = parse_snapshot(snapshot_text)
    note = None if server else (args.snapshot_note or "the instance printed no GPU or cgroup facts")
    started, clock = now_iso(), time.monotonic()
    nonce = f"{time.time_ns():x}"
    tests = {"reasoning": test_reasoning(api, args.model), "decode": test_decode(api, args.model),
             "tool_call": test_tool_call(api, args.model),
             "prefill": [test_prefill(api, args.model, label, text, nonce) for label, text in sources]}
    report = {"schema": SCHEMA, "profile": args.profile or None, "model": args.model, "runtime": args.runtime or None,
              "runtime_kind": args.runtime_kind or None, "endpoint": args.url, "instance": args.instance or None,
              "dph_total": float(args.dph) if re.fullmatch(r"[0-9]+(\.[0-9]+)?", args.dph) else None,
              "started_at": started, "finished_at": now_iso(), "duration_s": round(time.monotonic() - clock, 1),
              "pass": all(t["pass"] for t in (tests["reasoning"], tests["decode"], tests["tool_call"], *tests["prefill"])),
              "tests": tests, "server": server, "server_note": note}
    path = save(report, args.out)
    print(json.dumps(report, indent=2) if args.json else summary(report, path))
    if args.json:
        print(f"[{KIT}] report: {path}", file=sys.stderr)
    return 0 if report["pass"] else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
