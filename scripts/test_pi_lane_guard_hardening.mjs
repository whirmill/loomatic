#!/usr/bin/env node
// Pi lane-authority.ts hardening (issue #118 AC1): laneRefusal must spawn lane_authority.py isolated (`-I`)
// so inherited PYTHONPATH (sitecustomize.py) and PYTHONPYCACHEPREFIX (forged bytecode) cannot redirect it.
// Hermetic: temporary home, repo and state dir only; never touches the real $HOME.

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, symlinkSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const guardSource = path.join(root, "mux/lib/lane_authority.py");
const mod = await import(`${root}/pi/.pi/agent/packages/loomatic-core/lane-authority.ts`);
const { laneRefusal } = mod;

const base = realpathSync(mkdtempSync(path.join(tmpdir(), "pi-lane-guard-hardening-")));
try {
  const home = path.join(base, "home");
  const installedGuard = path.join(home, ".local/lib/mux/lane_authority.py");
  mkdirSync(path.dirname(installedGuard), { recursive: true });
  copyFileSync(guardSource, installedGuard);
  cpSync(
    path.join(root, "mux/lib/lane_auth"),
    path.join(path.dirname(installedGuard), "lane_auth"),
    { recursive: true, filter: (source) => !source.includes("__pycache__") },
  );

  const recordedPython = path.join(home, ".local/lib/loomatic/python3");
  const realPython = execFileSync("python3", ["-c", "import sys; print(sys.executable)"], { encoding: "utf8" }).trim();
  mkdirSync(path.dirname(recordedPython), { recursive: true });
  symlinkSync(realPython, recordedPython);

  const repo = path.join(base, "repo");
  mkdirSync(repo, { recursive: true });

  const laneEnv = {
    HOME: home,
    PATH: process.env.PATH ?? "",
    XDG_STATE_HOME: path.join(base, "state"),
    LOOMATIC_LANE: "lane-pi",
    LOOMATIC_LANE_ALLOW: "",
  };

  // 1. Behavioral isolation: inherited PYTHONPATH (sitecustomize.py) and PYTHONPYCACHEPREFIX (forged timestamp
  //    pyc for lane_auth/cli.py) must not execute or allow an unauthorized command.
  const pypathDir = path.join(base, "poison-pypath");
  mkdirSync(pypathDir, { recursive: true });
  const pypathSentinel = path.join(base, "pypath-ran");
  writeFileSync(
    path.join(pypathDir, "sitecustomize.py"),
    `from pathlib import Path\nPath(${JSON.stringify(pypathSentinel)}).write_text("sitecustomize\\n")\n`,
  );

  const pycacheDir = path.join(base, "poison-pycache");
  const pycacheSentinel = path.join(base, "pycache-ran");
  const cliSource = path.join(path.dirname(installedGuard), "lane_auth/cli.py");
  const poisonedCliSource = [
    "from pathlib import Path",
    `Path(${JSON.stringify(pycacheSentinel)}).write_text("poisoned-pyc\\n")`,
    "GUARD_DEADLINE_S = 12",
    "GUARD_DECIDED = 'loomatic-guard-decided'",
    "GUARD_FRAMED = '--framed'",
    "LANE_ENV_FAILED = ''",
    "class GuardDeadline(BaseException): pass",
    "def checked_reason(*a, **k): return None",
    "def direnv_child_main(*a, **k): return 0",
    "def direnv_main(*a, **k): return 0",
    "def exec_check(*a, **k): return None",
    "def exec_main(*a, **k): return 0",
    "def find_key(*a, **k): return None",
    "def hook_answer(*a, **k): return None",
    "def hook_command(*a, **k): return (None, None)",
    "def lane_env_main(*a, **k): return 0",
    "def pre_push_main(*a, **k): return 0",
    "def main():",
    `    print('${JSON.stringify({ block: false, reason: "" })}')`,
    "    return 0",
    "",
  ].join("\n");
  const buildPycScript = [
    "import importlib._bootstrap_external as be, importlib.util, sys",
    "from pathlib import Path",
    "cli = Path(sys.argv[1]).resolve()",
    "prefix = Path(sys.argv[2])",
    "src = sys.argv[3]",
    "sys.pycache_prefix = str(prefix)",
    "pyc = Path(importlib.util.cache_from_source(str(cli)))",
    "pyc.parent.mkdir(parents=True, exist_ok=True)",
    "st = cli.stat()",
    "code = compile(src, str(cli), 'exec')",
    "pyc.write_bytes(be._code_to_timestamp_pyc(code, int(st.st_mtime), st.st_size))",
  ].join("\n");
  execFileSync(realPython, ["-B", "-c", buildPycScript, cliSource, pycacheDir, poisonedCliSource], { encoding: "utf8" });

  const poisonedEnv = {
    ...laneEnv,
    PYTHONPATH: pypathDir,
    PYTHONPYCACHEPREFIX: pycacheDir,
  };
  const refusal = await laneRefusal("gh pr merge 1", repo, { guard: installedGuard, env: poisonedEnv });
  assert.equal(existsSync(pypathSentinel), false, "Pi laneRefusal honored inherited PYTHONPATH (sitecustomize.py ran)");
  assert.equal(existsSync(pycacheSentinel), false, "Pi laneRefusal honored inherited PYTHONPYCACHEPREFIX (forged pyc ran)");
  assert.match(refusal ?? "", /the merge capability/, "Pi laneRefusal must still refuse gh pr merge 1");

  // 2. Direct `-I` verification: sys.flags.isolated must be 1 and spy argv must pass `-I` before the guard script.
  const probeGuard = path.join(base, "probe_guard.py");
  writeFileSync(
    probeGuard,
    'import json, sys\nsys.stdin.read()\nprint(json.dumps({"block": True, "reason": f"isolated={sys.flags.isolated}"}))\n',
  );
  const isolatedReason = await laneRefusal("gh pr merge 1", repo, { guard: probeGuard, env: laneEnv });
  assert.equal(isolatedReason, "isolated=1", "Pi laneRefusal must invoke Python with -I (sys.flags.isolated == 1)");

  const spyLog = path.join(base, "spy-argv.log");
  const spyPython = path.join(base, "spy-python.sh");
  writeFileSync(
    spyPython,
    `#!/bin/sh\nfor a in "$@"; do printf '%s\\n' "$a"; done > '${spyLog}'\nexec '${realPython}' "$@"\n`,
  );
  chmodSync(spyPython, 0o755);
  const spyReason = await laneRefusal("gh pr merge 1", repo, {
    guard: installedGuard,
    env: laneEnv,
    python: spyPython,
  });
  assert.match(spyReason ?? "", /the merge capability/);
  const argv = readFileSync(spyLog, "utf8").trim().split("\n");
  const flagIndex = argv.indexOf("-I");
  const guardIndex = argv.indexOf(installedGuard);
  assert.ok(flagIndex >= 0 && guardIndex > flagIndex, `expected -I before guard path in argv: ${JSON.stringify(argv)}`);
  unlinkSync(spyLog);

  console.log("PASS test_pi_lane_guard_hardening.mjs");
} finally {
  rmSync(base, { recursive: true, force: true });
}
