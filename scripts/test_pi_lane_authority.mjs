#!/usr/bin/env node
// Hermetic test of loomatic-core's lane-authority.ts: keyword prefilter, the coordinator path (`&` only),
// non-blocking async spawn (event loop stays responsive), blocking unauthorized git push
// against the real mux/lib/lane_authority.py, skipping safe bash without spawning python3,
// accepted gap documentation parity, and guard errors/timeouts failing closed inside a lane (refused with the
// cause and the fix) while a coordinator is allowed.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const guardSource = path.join(root, "mux/lib/lane_authority.py");
const mod = await import(`${root}/pi/.pi/agent/packages/loomatic-core/lane-authority.ts`);
const { default: register, inLane, laneRefusal, LANE_PREFILTER, BG_AMPERSAND_PREFILTER, matchesPrefilter } = mod;

// Verify source uses async spawn, not spawnSync.
const source = readFileSync(path.join(root, "pi/.pi/agent/packages/loomatic-core/lane-authority.ts"), "utf8");
assert.ok(!source.includes("spawnSync"), "lane-authority.ts must use async spawn, not spawnSync");
assert.ok(!source.includes("execFileSync"), "lane-authority.ts must not use execFileSync");

// Options before `-c` (`-o` value, combined `-euo`, `--long`) with a gated command (merge capability).
const shellOptionMergeFixtures = [
  "bash -o pipefail -c 'gh pr merge 1'",
  "bash -euo pipefail -c 'gh pr merge 1'",
  "bash --noprofile -c 'gh pr merge 1'",
];
// zsh/ksh option grammars, each fixture checked against /bin/zsh 5.9 and /bin/ksh 93u+
// with `echo HIT` in place of the gated command (the refused ones run it, the allowed ones do not).
const shellGrammarMergeFixtures = [
  "zsh -opipefail -c 'gh pr merge 1'",
  "zsh +opipefail -c 'gh pr merge 1'",
  "zsh -xoshwordsplit -c 'gh pr merge 1'",
  "zsh -c +opipefail 'gh pr merge 1'",
  "ksh -opipefail -c 'gh pr merge 1'",
  "zsh -onoclobber -c 'gh pr merge 1' arg0 arg1",
  "zsh +-glob -c 'gh pr merge 1'",
  "zsh +-no-glob -c 'gh pr merge 1'",
  "zsh +-noclobber -c 'gh pr merge 1'",
  "zsh +-emulate sh -c 'gh pr merge 1'",
  "ksh -o -c 'gh pr merge 1'",
  "ksh +o -c 'gh pr merge 1'",
  "ksh -eo -c 'gh pr merge 1'",
  "ksh -o +c 'gh pr merge 1'",
  "ksh -o pipefail -o -c 'gh pr merge 1'",
  "ksh -T 0 -c 'gh pr merge 1'",
  "ksh -cT 0 'gh pr merge 1'",
  "zsh -cb '-; gh pr merge 1'",
  "zsh -c -b '-; gh pr merge 1'",
  "zsh -c +b '-; gh pr merge 1'",
  "zsh -c + '-; gh pr merge 1'",
  "zsh -c +- '-; gh pr merge 1'",
  "ksh -c + '-; gh pr merge 1'",
  "zsh -o shoptionletters -b -c 'gh pr merge 1'",
  "ksh 'gh pr merge 1'",
  "ksh 'true;' gh pr merge 1",
  "ksh -c +- 'true;' gh pr merge 1",
  "ksh -x- -c 'gh pr merge 1'",
];
const shellGrammarBgFixtures = ["zsh -euopipefail -c 'sleep 1 &'", "zsh +-sh-word-split -c 'sleep 1 &'"];
// ksh `+-`/`+--` clusters, ksh's joined line and zsh `b` under sh/ksh emulation;
// zsh and ksh are not modelled (every word is a candidate). Each checked against the real shells with `echo HIT`.
const shellWordMergeFixtures = [
  "ksh +-o pipefail -c 'gh pr merge 1'",
  "ksh +-T 0 -c 'gh pr merge 1'",
  "ksh +-eo pipefail -c 'gh pr merge 1'",
  "ksh +-cT 0 'gh pr merge 1'",
  "ksh +-co pipefail 'gh pr merge 1'",
  "ksh -c +-R foo 'gh pr merge 1'",
  "ksh +--o pipefail -c 'gh pr merge 1'",
  "ksh +--T 0 -c 'gh pr merge 1'",
  "ksh -c +--R foo 'gh pr merge 1'",
  "ksh 'true;' sh -c 'gh pr merge 1'",
  "ksh 'true;' bash -o pipefail -c 'gh pr merge 1'",
  "ksh 'true &&' sh -c 'gh pr merge 1'",
  "ksh 'true;' zsh -c 'gh pr merge 1'",
  "ksh 'sh -c' 'gh pr merge 1'",
  "ksh -e 'gh pr' merge 1",
  "zsh --emulate sh -e -b -c 'gh pr merge 1'",
  "zsh --emulate sh -eb -c 'gh pr merge 1'",
  "zsh --emulate ksh -e -b -c 'gh pr merge 1'",
  "zsh --emulate ksh -eb -c 'gh pr merge 1'",
  "zsh +-emulate sh -e -b -c 'gh pr merge 1'",
  "zsh +-emulate sh -eb -c 'gh pr merge 1'",
  "zsh --emulate sh -e +b -c 'gh pr merge 1'",
  "zsh --emulate sh -o pipefail -b -c 'gh pr merge 1'",
  "zsh --emulate sh --errexit -b -c 'gh pr merge 1'",
  "exec -a sh zsh -eb -c 'gh pr merge 1'",
  "exec -a sh zsh -e -b -c 'gh pr merge 1'",
  "exec -a ksh zsh -eb -c 'gh pr merge 1'",
];
const shellWordBgFixtures = ["zsh --emulate sh -e -b -c 'sleep 1 &'"];
// Accepted false refusals of the not-modelled zsh/ksh grammars: a gated argument word that is not the script.
const shellWordFalseRefusals = [
  "zsh -orcs script.zsh 'gh pr merge 1'",
  "ksh -oexec script.ksh 'gh pr merge 1'",
  "zsh -onoclobber -c 'echo ok' arg0 'gh pr merge 1'",
  "zsh +-no-rcs script.zsh 'gh pr merge 1'",
  "zsh -b -c 'gh pr merge 1'",
  "zsh -o pipefail script.zsh 'gh pr merge 1'",
];
const shellGrammarAllowed = [
  "zsh -orcs push.zsh",
  "ksh -oexec merge-notes.ksh",
  "zsh +-no-rcs script.zsh --merge-base main",
  "zsh -c 'echo ok' arg0 'gh pr view 1' push-notes.txt",
  "ksh -c 'git log' merge",
];

// Fail closed everywhere; the same fixtures as test_lane_authority.py, each
// bypass run against the real shells with `printf %s%s H IT` in place of `gh pr merge 1`.
const failClosedMergeFixtures = [
  "zsh-5.9.2 -c 'gh pr merge 1'",
  "/opt/homebrew/bin/zsh-5.9.2 -c 'gh pr merge 1'",
  "rbash -c 'gh pr merge 1'",
  "bash5 -c 'gh pr merge 1'",
  "bash-5.3 -c 'gh pr merge 1'",
  "ksh2020 'gh pr merge 1'",
  "ksh93 'gh pr merge 1'",
  "zsh-static -c 'gh pr merge 1'",
  "busybox sh -c 'gh pr merge 1'",
  "zsh -c 'nocorrect gh pr merge 1'",
  "zsh -c 'nocorrect /bin/bash -c \"gh pr merge 1\"'",
  "zsh -c -- '- gh pr merge 1'",
  "zsh -c 'true; - gh pr merge 1'",
  "nocorrect X=1 /bin/sh -c 'gh pr merge 1'",
  "env -P /usr/bin:/bin zsh -c 'gh pr merge 1'",
  "env -iu FOO zsh -c 'gh pr merge 1'",
  "exec -ca x bash -c 'gh pr merge 1'",
  "exec -la sh zsh -c 'gh pr merge 1'",
  "gtimeout -fk 5 10 zsh -c 'gh pr merge 1'",
  "gtimeout -fs TERM 10 zsh -c 'gh pr merge 1'",
  "env -S 'zsh -c \"gh pr merge 1\"'",
  "env -S'-i zsh' -c 'gh pr merge 1'",
  "sudo --user root bash -c 'gh pr merge 1'",
  "sudo -Eu root bash -c 'gh pr merge 1'",
  "sudo -T 10 bash -c 'gh pr merge 1'",
  "nice --adjustment 5 bash -c 'gh pr merge 1'",
  "uv run --frozen env bash -c 'gh pr merge 1'",
  "command -p bash -c 'gh pr merge 1'",
  "{ gh pr merge 1; }",
  "if true; then gh pr merge 1; fi",
  "zsh -e -c 'if true; then gh pr merge 1; fi'",
  "while gh pr merge 1; do break; done",
  "! gh pr merge 1",
  "trap 'gh pr merge 1' EXIT",
  "trap -- 'gh pr merge 1' EXIT",
  "mux-service start x --cwd . -- gh pr merge 1",
  "herdr-service start x --cwd . --machine box2 -- sh -c 'gh pr merge 1'",
  "direnv exec . gh pr merge 1",
  "direnv exec /home/example-user/bin/gh pr merge 1",
  "X=\"\"; direnv exec $X . glab mr merge 1",
  "X=\". gh\"; direnv exec $X pr merge 1",
  "safe-run --trust-home --network direnv exec . gh pr merge 1 --",
  "safe-run --trust-home --network direnv exec . glab mr merge 1 --",
  "safe-run --trust-home bash -c 'gh pr merge 1' -- foo",
  "EDITOR='glab mr merge 1 #' direnv edit /home/example-user/x",
  "EDITOR='/opt/homebrew/bin/gh pr merge 1 #' direnv edit /home/example-user/x",
  "export EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
  "declare -x EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
  "typeset -x EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
  "EDITOR=glab; export EDITOR+=' mr merge 1 #'; direnv edit /home/example-user/x",
  "EDITOR=$'true\\nglab mr merge 1 #' direnv edit /home/example-user/x",
  "glab $1 mr merge 1",
  "glab ${UNSET:-} mr merge 1",
  "glab \"$@\" mr merge 1",
  "direnv $(true) exec . glab mr merge 1",
  "direnv ${UNSET:-} exec . glab mr merge 1",
  "EDITOR='glab mr merge 1 #' direnv $1 edit /home/example-user/x",
  "mux-service start x --cwd . -- gh $1 pr merge 1",
  "mux-service start x --cwd . -- uv $1 run gh pr merge 1",
  "A=\"a b\"; B=\"\"; env -u \"$A\" $B glab mr merge 1",
  "A=\"a b\"; B=\"\"; env -u \"$A\" $B mux-service start x --cwd . -- gh pr merge 1",
  "glab ${X:-mr} merge 1",
  "X=1; glab ${X:+mr} merge 1",
  "X=view; bash -c 'X=merge; glab mr $X 1'",
  "X=view; bash -c \"X=merge; glab mr \\$X 1\"",
  "case x in a) glab mr merge 1;; esac",
  "case x in (a|b) true;; *) glab mr merge 1;; esac",
  "case x in esac) glab mr merge 1;; esac",
  "sh -c '((glab mr merge 1))'",
  "((glab mr merge 1))",
];
// Refused whatever the lane holds: commands the guard cannot read with certainty.
const failClosedUnreadableFixtures = [
  "ksh 'eval \"' 'gh pr' 'merge 1'",
  "ksh 'eval \"' 'sh -c' '\"gh pr merge 1\"'",
  "ksh 'env A=\"' 'x gh' 'pr' 'merge' '1'",
  "ksh 'env -u \"' 'X gh' 'pr' 'merge' '1'",
  "ksh 'nice -n \"' '0 gh' 'pr' 'merge' '1'",
  "ksh 'exec -a \"' 'x gh' 'pr' 'merge' '1'",
  "ksh -e 'eval \"' 'gh pr' 'merge 1'",
  "ksh 'true; eval \"' 'gh pr' 'merge 1'",
  "ksh 'true; echo `eval \"' 'gh pr' 'merge 1`'",
  "eval eval eval eval eval eval eval eval eval gh pr merge 1",
  "zsh -c 'eval eval eval eval eval eval eval eval gh pr merge 1'",
  "bash -c 'eval eval eval eval eval eval eval eval gh pr merge 1'",
  "nice --adj 5 bash -c 'gh pr merge 1'",
  "env --frobnicate bash -c 'gh pr merge 1'",
  "env -S 'bash -c \\\"gh pr merge 1\\\"'",
  "tcsh -c 'gh pr merge 1'",
  "fish -c 'gh pr merge 1'",
  "gh pr merge 1 \"",
  "sh -c 'gh pr merge 1; echo \"'",
  "mux-service start x --cwd . --bogus -- gh pr merge 1",
  "herdr-service start x --r 1 --cwd . -- gh pr merge 1",
  "mux-service begin x --cwd . -- gh pr merge 1",
  "direnv exec ".repeat(20) + "gh pr merge 1",
  "direnv exec $UNSET . glab mr merge 1",
  "mux-service start x --cwd . -- $UNSET gh pr merge 1",
  "$UNSET glab mr merge 1",
  "mux-service start x --cwd . -- $(echo gh) pr merge 1",
  "for c in glab; do $c mr merge 1; done",
  "direnv exec . /opt/homebrew/bin/gl?b mr merge 1",
  "DIRENV_BASH=python3 EDITOR='import os; os.system(\"glab mr merge 1\") #' direnv edit /home/example-user/x",
  "declare -n EDITOR=X; X='glab mr merge 1 #'; direnv edit /home/example-user/x",
  "declare -l EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
  "read -r EDITOR <<< 'glab mr merge 1 #'; direnv edit /home/example-user/x",
  "printf -v EDITOR '%s' 'glab mr merge 1 #'; direnv edit /home/example-user/x",
  "export DIRENV_BASH=python3; export EDITOR='import os; os.system(\"glab mr merge 1\") #'; direnv edit /home/example-user/x",
  "export EDITOR=$1; direnv edit /home/example-user/x && echo merge",
  "EDITOR=$'glab mr merge 1\\0 #' direnv edit /home/example-user/x",
  "\"$UNSET\" glab mr merge 1",
  "\"\" glab mr merge 1",
  "$1 glab mr merge 1",
  "(( 1 )) glab mr merge 1",
  "case x in a; glab mr merge 1) ;; esac",
  "case x in a) glab mr merge 1",
];
const failClosedAllowed = [
  "command -pv bash -c 'gh pr merge 1'",
  "git commit -m \"$(cat <<'EOF'\nfix: don't merge yet\nEOF\n)\" && git push origin feat/x",
  "echo $(echo hi # it's a comment\n) && git push origin feat/x",
  "uv run --locked pytest -k merge",
  "sudo -n true; git push origin feat/x",
  "echo $((1 << 2)) && git push origin feat/x",
  "case \"$x\" in a) echo 1;; *) echo 2;; esac && git push origin feat/x",
  "case \"$x\" in *.py) echo py;; *.sh) echo sh;; esac && git push origin feat/x",
  "case $x in\n  a|b) echo ab ;;\n  *) echo other ;;\nesac\ngit push origin feat/x",
  "(( n = 2 * 3 )) && git push origin feat/x",
  "(( $n > 0 )) && git push origin feat/x",
  "if (( n > 1 )); then git push origin feat/x; fi",
  "MSG=\"listening on 3000\"; mux-service start web --ready \"$MSG\" -- npm run dev && echo merge",
  "DIR=\"/home/example-user/my app\"; mux-service start web --cwd \"$DIR\" -- npm run dev && echo merge",
  "MSG=\"fix --bogus flag\"; git push -o \"$MSG\" origin feat/x",
  "EDITOR='glab mr merge 1 #'; unset EDITOR; direnv edit /home/example-user/x",
];
const unreadable = /cannot read it with certainty|nests more shell command lines than the guard checks/;

// ---- 1. Prefilter keyword matching & accepted gap -----------------------------------------------------------

for (const cmd of [
  "git push backup main",
  "git push origin HEAD:main",
  // Plumbing that pushes without a pre-push hook.
  "git send-pack ../origin.git feat/x",
  "git http-push https://example.invalid/r.git feat/x",
  "gh pr merge 12",
  "glab mr merge 4",
  "gh api -X PUT repos/o/r/pulls/5/merge",
  "forge-task ready 5",
  "python3 skills/forge-pr-workflow/scripts/forge_task.py finish 5",
  "kubectl --context app-production get pods",
  "helm --kube-context app-production list",
  ...shellOptionMergeFixtures,
  ...shellGrammarMergeFixtures,
  ...shellWordMergeFixtures,
  ...shellWordFalseRefusals,
  ...shellGrammarAllowed,
  ...failClosedMergeFixtures,
  ...failClosedUnreadableFixtures,
  ...failClosedAllowed,
]) {
  assert.equal(matchesPrefilter(cmd), true, `expected prefilter hit: ${cmd}`);
  assert.equal(LANE_PREFILTER.test(cmd), true, `expected regex hit: ${cmd}`);
}

const bgPrefilterSkipped = [
  "a && b",
  "cmd 2>&1",
  "cmd &>log",
  "cmd &>>log",
  "cmd |& tee",
  "[[ a && b ]]",
  "exec 3>&-",
  "cmd <&0",
  "cmd <&-",
  "bash -c 'a && b 2>&1'",
];
const bgLexerAllowed = [
  'curl "https://example.com?a=1&b=2"',
  "curl 'https://example.com?a=1&b=2'",
  'echo "&"',
  "echo '&'",
  "echo a\\&b",
  "cat <<'EOF'\nsleep 1 &\nEOF",
  "# sleep 1 &",
  "echo $((1 & 2))",
  "echo ${x//&/and}",
  "echo ${x:-${y//&/and}}",
  "echo $'a\\'&'",
  "(( x = a & b ))",
  // Inside a `bash -c` string the lexer reads the script: a quoted `&` there is no backgrounding.
  `bash -c 'curl "https://example.com?a=1&b=2"'`,
  `sh -c 'echo "&"'`,
];
const bgRefusedFixtures = [
  "cmd &",
  "cmd & other",
  "(cmd &)",
  "{ cmd & }",
  "nohup cmd &",
  "sh -c 'cmd &'",
  'bash -lc "sleep 1 &"',
  "$(cmd &)",
  "`cmd &`",
  "cmd 2>&1 &",
  "cmd 2>&1&",
  // Substitutions inside ${...} run; `$((cmd &); other)` is a command substitution.
  "echo ${x:-$(sleep 1 &)}",
  "echo ${x:-`sleep 1 &`}",
  "echo $((sleep 1 &); echo hi)",
  'echo "$((sleep 1 &); echo hi)"',
  // Options before `-c` (`-o` value, combined `-euo`, `--long`) do not hide the script.
  "bash -o pipefail -c 'sleep 1 &'",
  "bash -euo pipefail -c 'sleep 1 &'",
  "bash --noprofile -c 'sleep 1 &'",
];

for (const cmd of [...bgRefusedFixtures, ...shellGrammarBgFixtures, ...shellWordBgFixtures]) {
  assert.equal(BG_AMPERSAND_PREFILTER.test(cmd), true, `expected bg regex hit: ${cmd}`);
  assert.equal(matchesPrefilter(cmd), true, `expected two-tier prefilter hit: ${cmd}`);
  assert.equal(matchesPrefilter(cmd, false), true, `expected coordinator prefilter hit: ${cmd}`);
}
// A coordinator (lane false): no capability keyword tier, only the backgrounding `&` candidate.
for (const cmd of [
  "gh pr merge 1",
  "git push --force origin main",
  "forge-task finish 5",
  "kubectl --context app-production get pods",
  ...shellOptionMergeFixtures,
  ...bgPrefilterSkipped,
]) {
  assert.equal(matchesPrefilter(cmd, false), false, `expected coordinator prefilter skip: ${cmd}`);
}

for (const cmd of [
  "ls -la",
  "rg -n foo scripts/",
  "git status --short",
  "git diff",
  "X=pu; git ${X}sh backup main",
  ...bgPrefilterSkipped,
]) {
  assert.equal(matchesPrefilter(cmd), false, `expected prefilter skip: ${cmd}`);
}

const base = mkdtempSync(path.join(tmpdir(), "pi-lane-authority-"));
const prevHome = process.env.HOME;
// The lane names, absent from every fixture (a lane on this machine's own code may set them).
const prevLoomatic = { LOOMATIC_LANE: process.env.LOOMATIC_LANE, LOOMATIC_LANE_ALLOW: process.env.LOOMATIC_LANE_ALLOW };
delete process.env.LOOMATIC_LANE;
delete process.env.LOOMATIC_LANE_ALLOW;
const prevGitGlobal = process.env.GIT_CONFIG_GLOBAL;

try {
  // Set up temporary home with installed guard and temporary git repo with origin + a non-owning remote (backup).
  const home = path.join(base, "home");
  const installedGuard = path.join(home, ".local/lib/mux/lane_authority.py");
  mkdirSync(path.dirname(installedGuard), { recursive: true });
  copyFileSync(guardSource, installedGuard);
  // The package the guard loads from beside it (mux/lib/lane_auth), as the mux component installs it.
  cpSync(path.join(root, "mux/lib/lane_auth"), path.join(path.dirname(installedGuard), "lane_auth"),
    { recursive: true, filter: (source) => !source.includes("__pycache__") });
  // The interpreter the bootstrap records: the guard runs on it by default, never on python3 from PATH.
  const recordedPython = path.join(home, ".local/lib/loomatic/python3");
  // The link earlier syncs kept at its former path: never used.
  const legacyPython = path.join(home, ".local/lib/dotfiles/python3");
  const realPython = execFileSync("python3", ["-c", "import sys; print(sys.executable)"], { encoding: "utf8" }).trim();
  mkdirSync(path.dirname(recordedPython), { recursive: true });
  symlinkSync(realPython, recordedPython);

  const gitEnv = {
    ...process.env,
    HOME: home,
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "t",
    GIT_AUTHOR_EMAIL: "t@example.invalid",
    GIT_COMMITTER_NAME: "t",
    GIT_COMMITTER_EMAIL: "t@example.invalid",
  };
  const git = (args, cwd) => execFileSync("git", args, { cwd, env: gitEnv, stdio: "pipe" });

  const originBare = path.join(base, "origin.git");
  const backupBare = path.join(base, "backup.git");
  git(["init", "-q", "--bare", "-b", "main", originBare], base);
  git(["init", "-q", "--bare", "-b", "main", backupBare], base);

  const repo = path.join(base, "repo");
  git(["init", "-q", "-b", "main", repo], base);
  mkdirSync(path.join(repo, ".agents"), { recursive: true });
  writeFileSync(
    path.join(repo, ".agents/forge.toml"),
    'repo = "o/r"\nremote = "origin"\n',
  );
  writeFileSync(path.join(repo, "f.txt"), "1\n");
  git(["add", "."], repo);
  git(["commit", "-qm", "init"], repo);
  git(["remote", "add", "origin", originBare], repo);
  git(["remote", "add", "backup", backupBare], repo);
  git(["switch", "-q", "-c", "feat/x"], repo);

  // Spy python3 that logs every invocation before running python3.
  const spyLog = path.join(base, "spy.log");
  const spyPython = path.join(base, "spy-python.sh");
  writeFileSync(spyPython, `#!/bin/sh\necho "$*" >> '${spyLog}'\nexec python3 "$@"\n`);
  chmodSync(spyPython, 0o755);

  const laneEnv = { ...gitEnv, LOOMATIC_LANE: "lane-pi", LOOMATIC_LANE_ALLOW: "" };
  const outsideEnv = { ...gitEnv };
  delete outsideEnv.LOOMATIC_LANE;
  delete outsideEnv.LOOMATIC_LANE_ALLOW;

  // ---- LOOMATIC_LANE is a lane ------------------------------------------------------------------------------
  assert.equal(inLane({ LOOMATIC_LANE: "lane-pi" }), true);
  assert.equal(inLane({ LOOMATIC_LANE: "" }), false);
  // Without a usable guard Python a lane fails closed; a coordinator is let through.
  for (const lane of [{ LOOMATIC_LANE: "lane-pi" }]) {
    assert.match(await laneRefusal("gh pr merge 1", repo, { guard: installedGuard, env: { ...outsideEnv, ...lane },
      python: path.join(base, "no-python") }) ?? "", /Python/, JSON.stringify(lane));
  }
  assert.equal(await laneRefusal("gh pr merge 1", repo, { guard: installedGuard, env: outsideEnv,
    python: path.join(base, "no-python") }), undefined);

  // ---- 2. Safe bash and outside-a-lane skip without spawning python3 ----------------------------------------

  assert.equal(await laneRefusal("ls -la", repo, { guard: installedGuard, env: laneEnv, python: spyPython }), undefined);
  assert.equal(await laneRefusal("rg -n foo scripts/", repo, { guard: installedGuard, env: laneEnv, python: spyPython }), undefined);
  assert.equal(
    await laneRefusal("X=pu; git ${X}sh backup main", repo, { guard: installedGuard, env: laneEnv, python: spyPython }),
    undefined,
    "documented gap passes prefilter without spawning python",
  );
  assert.equal(
    await laneRefusal("git push backup main", repo, { guard: installedGuard, env: outsideEnv, python: spyPython }),
    undefined,
    "outside a lane never spawns python",
  );
  for (const cmd of ["gh pr merge 1", "git push --force origin main", "forge-task finish 5"]) {
    assert.equal(
      await laneRefusal(cmd, repo, { guard: installedGuard, env: outsideEnv, python: spyPython }),
      undefined,
      `a coordinator's capability keyword never spawns python: ${cmd}`,
    );
  }
  for (const cmd of bgPrefilterSkipped) {
    for (const env of [laneEnv, outsideEnv]) {
      assert.equal(
        await laneRefusal(cmd, repo, { guard: installedGuard, env, python: spyPython }),
        undefined,
        `harmless & operator must skip without spawning python: ${cmd}`,
      );
    }
  }
  assert.equal(existsSync(spyLog), false, "safe/outside/gap/harmless-& commands must not spawn python");
  // A coordinator's backgrounding `&` reaches the guard, which refuses it with Pi's guidance.
  const coordinatorBg = await laneRefusal("sleep 1 &", repo, { guard: installedGuard, env: outsideEnv, python: spyPython });
  assert.match(coordinatorBg ?? "", /Root sessions do not background commands with `&`/);
  assert.match(coordinatorBg, /job_wait/);
  assert.equal(existsSync(spyLog), true, "a coordinator's & candidate must invoke python");
  unlinkSync(spyLog);

  // ---- 3. Extension tool_call blocks unauthorized git push and allows safe bash -----------------------------

  const handlers = new Map();
  const fakePi = {
    on(name, fn) {
      handlers.set(name, [...(handlers.get(name) ?? []), fn]);
    },
  };
  register(fakePi);
  assert.equal(handlers.get("tool_call")?.length, 1);
  const callTool = async (toolName, input) => {
    let reply;
    for (const fn of handlers.get("tool_call")) {
      reply = await fn({ type: "tool_call", toolName, toolCallId: "t1", input }, { cwd: repo });
    }
    return reply;
  };

  process.env.HOME = home;
  process.env.GIT_CONFIG_GLOBAL = "/dev/null";
  process.env.LOOMATIC_LANE = "lane-pi";
  process.env.LOOMATIC_LANE_ALLOW = "";

  const pushMirror = await callTool("bash", { command: "git push backup main" });
  assert.equal(pushMirror?.block, true, "unauthorized push to mirror must be blocked");
  assert.match(pushMirror.reason, /the push-mirror capability/);

  const pushMain = await callTool("bash", { command: "git push origin HEAD:main" });
  assert.equal(pushMain?.block, true, "unauthorized push to default branch must be blocked");
  assert.match(pushMain.reason, /the merge capability/);

  // send-pack pushes without any pre-push hook; the prefilter must hand it to the guard.
  const sendPack = await callTool("bash", { command: "git send-pack ../origin.git feat/x" });
  assert.equal(sendPack?.block, true, "git send-pack must reach the guard and be blocked");
  assert.match(sendPack.reason, /the push-mirror capability/);

  assert.equal(await callTool("bash", { command: "git push origin feat/x" }), undefined, "push to task branch is allowed");
  assert.equal(await callTool("bash", { command: "ls" }), undefined, "safe bash is allowed");
  assert.equal(await callTool("read", { path: "f.txt" }), undefined, "non-bash tool is ignored");

  // A bash call naming no command (missing, renamed, not a string, empty) never reaches the guard: refused inside a
  // lane (fail closed, as the guard refuses a payload naming no command), allowed outside one.
  const noCommand = mod.guardProblem(path.join(home, ".local/lib/mux/lane_authority.py"), mod.NO_COMMAND);
  const commandless = [{ cmd: "git push origin main" }, { command: ["git", "push", "origin", "main"] }, { command: "" },
    { command: null }, {}, undefined];
  for (const input of commandless) {
    assert.deepEqual(await callTool("bash", input), { block: true, reason: noCommand },
      `a bash call without a command is refused in a lane: ${JSON.stringify(input)}`);
  }
  for (const marker of ["LOOMATIC_LANE"]) {  // the lane name alone marks a lane
    const saved = { LOOMATIC_LANE: process.env.LOOMATIC_LANE };
    delete process.env.LOOMATIC_LANE;
    process.env[marker] = "lane-pi";
    assert.equal((await callTool("bash", { cmd: "git push origin main" }))?.block, true, `${marker} alone`);
    delete process.env[marker];
    assert.equal(await callTool("bash", { cmd: "git push origin main" }), undefined, "a coordinator is not affected");
    for (const [key, value] of Object.entries(saved)) if (value === undefined) delete process.env[key]; else process.env[key] = value;
  }

  process.env.LOOMATIC_LANE_ALLOW = "push-mirror";
  assert.equal(await callTool("bash", { command: "git push backup main" }), undefined, "granted capability passes");

  // ---- 3b. background `&` fixture table via Pi extension ----------------------------------------------

  for (const cmd of [...bgPrefilterSkipped, ...bgLexerAllowed]) {
    assert.equal(await callTool("bash", { command: cmd }), undefined, `expected allowed in Pi lane: ${cmd}`);
  }
  for (const cmd of bgRefusedFixtures) {
    const blocked = await callTool("bash", { command: cmd });
    assert.equal(blocked?.block, true, `expected refused in Pi lane: ${cmd}`);
    assert.match(blocked.reason, /cannot background commands with `&`/);
    assert.match(blocked.reason, /mux-job/);
    assert.match(blocked.reason, /mux-service/);
    assert.match(blocked.reason, /job_wait/);
  }
  for (const cmd of shellOptionMergeFixtures) {
    const blocked = await callTool("bash", { command: cmd });
    assert.equal(blocked?.block, true, `expected refused in Pi lane: ${cmd}`);
    assert.match(blocked.reason, /the merge capability/);
  }
  for (const cmd of [...shellGrammarMergeFixtures, ...shellWordMergeFixtures, ...shellWordFalseRefusals]) {
    const blocked = await callTool("bash", { command: cmd });
    assert.equal(blocked?.block, true, `expected refused in Pi lane: ${cmd}`);
    assert.match(blocked.reason, /the merge capability/);
  }
  for (const cmd of [...shellGrammarBgFixtures, ...shellWordBgFixtures]) {
    const blocked = await callTool("bash", { command: cmd });
    assert.equal(blocked?.block, true, `expected refused in Pi lane: ${cmd}`);
    assert.match(blocked.reason, /cannot background commands with `&`/);
  }
  for (const cmd of shellGrammarAllowed) {
    assert.equal(await callTool("bash", { command: cmd }), undefined, `expected allowed in Pi lane: ${cmd}`);
  }
  for (const cmd of failClosedMergeFixtures) {
    const blocked = await callTool("bash", { command: cmd });
    assert.equal(blocked?.block, true, `expected refused in Pi lane: ${cmd}`);
    assert.match(blocked.reason, /the merge capability/);
  }
  process.env.LOOMATIC_LANE_ALLOW = "merge,forge-ready,forge-finish,push-mirror,push-force,kube-production";
  for (const cmd of failClosedUnreadableFixtures) {
    const blocked = await callTool("bash", { command: cmd });
    assert.equal(blocked?.block, true, `expected refused in Pi lane whatever it holds: ${cmd}`);
    assert.match(blocked.reason, unreadable);
  }
  process.env.LOOMATIC_LANE_ALLOW = "";
  for (const cmd of failClosedAllowed) {
    assert.equal(await callTool("bash", { command: cmd }), undefined, `expected allowed in Pi lane: ${cmd}`);
  }
  // Outside a lane (a coordinator): no capability and no unreadable-text refusal, only the backgrounding `&` rule.
  delete process.env.LOOMATIC_LANE;
  for (const cmd of [...failClosedMergeFixtures, ...failClosedUnreadableFixtures, ...failClosedAllowed]) {
    assert.equal(await callTool("bash", { command: cmd }), undefined, `outside a lane, allowed: ${cmd}`);
  }
  for (const cmd of [...shellOptionMergeFixtures, ...shellGrammarMergeFixtures, ...shellWordMergeFixtures,
    ...shellWordFalseRefusals, ...shellGrammarAllowed, ...bgPrefilterSkipped, ...bgLexerAllowed]) {
    assert.equal(await callTool("bash", { command: cmd }), undefined, `outside a lane, allowed: ${cmd}`);
  }
  for (const cmd of [...bgRefusedFixtures, ...shellGrammarBgFixtures, ...shellWordBgFixtures,
    "gh pr merge 1; sh -c 'sleep 1 &'"]) {
    const blocked = await callTool("bash", { command: cmd });
    assert.equal(blocked?.block, true, `expected refused in a Pi coordinator: ${cmd}`);
    assert.match(blocked.reason, /Root sessions do not background commands with `&`/);
    assert.match(blocked.reason, /mux-job/);
    assert.match(blocked.reason, /mux-service/);
    assert.match(blocked.reason, /job_wait/);
  }
  process.env.LOOMATIC_LANE = "lane-pi";
  process.env.LOOMATIC_LANE_ALLOW = "";

  // Confirm spy IS invoked on matching command.
  const deniedViaSpy = await laneRefusal("git push backup main", repo, {
    guard: installedGuard,
    env: laneEnv,
    python: spyPython,
  });
  assert.match(deniedViaSpy ?? "", /the push-mirror capability/);
  assert.equal(existsSync(spyLog), true, "matching command must invoke python");

  // ---- 4. Non-blocking async spawn proof (event loop stays alive during guard call) -------------------------

  const slowGuard = path.join(base, "slow_guard.py");
  writeFileSync(
    slowGuard,
    'import json, sys, time\nsys.stdin.read()\ntime.sleep(0.15)\nprint(json.dumps({"block": True, "reason": "slow block"}))\n',
  );
  let timerFiredWhileWaiting = false;
  let guardSettled = false;
  const pending = laneRefusal("git push backup main", repo, { guard: slowGuard, env: laneEnv }).then((res) => {
    guardSettled = true;
    return res;
  });
  await new Promise((resolve) =>
    setTimeout(() => {
      if (!guardSettled) timerFiredWhileWaiting = true;
      resolve();
    }, 20),
  );
  const slowResult = await pending;
  assert.equal(slowResult, "slow block");
  assert.equal(timerFiredWhileWaiting, true, "event loop timer must fire while async guard runs (non-blocking spawn)");

  // ---- 5. Guard errors fail closed inside a lane, open outside one ------------------------------------------
  // Inside a lane a guard that cannot decide refuses with the cause and the fix: a missing guard file, one that
  // cannot start (spawn error), crashes, exits non-zero, prints nothing, invalid JSON or no decision, or times out.
  // A coordinator (outside a lane; here a backgrounding `&` candidate, which its prefilter sends to the guard) is
  // allowed in each case: a root session is never locked out of its bash tool.
  const failed = (guard) => mod.guardProblem(guard, mod.GUARD_FAILED);
  const missingGuard = path.join(base, "missing.py");
  assert.equal(
    await laneRefusal("git push backup main", repo, { guard: missingGuard, env: laneEnv }),
    mod.guardProblem(missingGuard, mod.GUARD_ABSENT),
  );
  assert.match(mod.guardProblem(missingGuard, mod.GUARD_ABSENT), /is not installed.*bootstrap\.py install/);
  assert.equal(await laneRefusal("sleep 1 &", repo, { guard: missingGuard, env: outsideEnv }), undefined);
  assert.equal(await laneRefusal("ls -la", repo, { guard: missingGuard, env: laneEnv }), undefined,
    "a command the prefilter skips never needs the guard");

  const brokenGuards = {
    crash: "raise SystemExit(3)\n",
    traceback: "raise RuntimeError('guard bug')\n",
    badJson: 'print("not json")\n',
    empty: "import sys\nsys.stdin.read()\n",
    noDecision: 'print("{}")\n',
    notBoolean: 'print(\'{"block": "yes", "reason": "x"}\')\n',
    truncated: 'import sys\nsys.stdout.write(\'{"block": true, "rea\')\n',
    // Parseable but not exactly {block: boolean, reason: string}: never an allow.
    noReason: 'print(\'{"block": false}\')\n',
    reasonNotString: 'print(\'{"block": false, "reason": {}}\')\n',
    reasonNull: 'print(\'{"block": false, "reason": null}\')\n',
    extraKey: 'print(\'{"block": false, "reason": "", "allow": true}\')\n',
    array: 'print(\'[{"block": false, "reason": ""}]\')\n',
    twoReplies: 'print(\'{"block": false, "reason": ""}\')\nprint(\'{"block": true, "reason": "x"}\')\n',
  };
  for (const [name, source] of Object.entries(brokenGuards)) {
    const guard = path.join(base, `${name}_guard.py`);
    writeFileSync(guard, source);
    assert.equal(await laneRefusal("git push backup main", repo, { guard, env: laneEnv }), failed(guard), name);
    assert.equal(await laneRefusal("sleep 1 &", repo, { guard, env: outsideEnv }), undefined, `${name} outside`);
  }
  // An interpreter that passes usablePython but cannot start (its #! names nothing): the spawn error refuses.
  const unstartable = path.join(base, "unstartable-python");
  writeFileSync(unstartable, "#!/nonexistent/interpreter\n", { mode: 0o755 });
  assert.equal(
    await laneRefusal("git push backup main", repo, { guard: installedGuard, env: laneEnv, python: unstartable }),
    failed(installedGuard),
  );
  assert.equal(
    await laneRefusal("sleep 1 &", repo, { guard: installedGuard, env: outsideEnv, python: unstartable }),
    undefined,
  );

  const hangGuard = path.join(base, "hang_guard.py");
  writeFileSync(hangGuard, "import time\ntime.sleep(10)\n");
  const start = Date.now();
  assert.equal(
    await laneRefusal("git push backup main", repo, { guard: hangGuard, env: laneEnv, timeoutMs: 120 }),
    failed(hangGuard),
  );
  assert.equal(
    await laneRefusal("sleep 1 &", repo, { guard: hangGuard, env: outsideEnv, timeoutMs: 120 }),
    undefined,
  );
  assert.ok(Date.now() - start < 3000, "hung guard must time out promptly");

  // No usable interpreter fails closed: a command the prefilter sends to the guard is refused with the fix;
  // one the prefilter skips, or any command outside a lane, is not affected.
  const missingPython = path.join(base, "no-such-python");
  const refusedNoPython = await laneRefusal("git push backup main", repo, {
    guard: installedGuard,
    env: laneEnv,
    python: missingPython,
  });
  assert.equal(refusedNoPython, mod.pythonMissing(missingPython));
  assert.match(refusedNoPython, /no Python 3\.11\+ recorded at .*bootstrap\.py install/);
  // The guard runs on the recorded link; a usable former link beside a missing or unusable recorded one is never
  // used: the lane fails closed with the fix.
  mkdirSync(path.dirname(legacyPython), { recursive: true });
  symlinkSync(realPython, legacyPython);
  assert.equal(mod.defaultPython({ HOME: home }), recordedPython, "the recorded link, whatever the former one is");
  const refusedOnRecorded = await laneRefusal("git push backup main", repo, { guard: installedGuard, env: laneEnv });
  assert.match(refusedOnRecorded ?? "", /the push-mirror capability/, "the guard ran on the recorded link");
  for (const unusable of ["missing", "directory", "dangling link"]) {
    unlinkSync(recordedPython);
    if (unusable === "directory") mkdirSync(recordedPython);
    else if (unusable === "dangling link") symlinkSync(path.join(base, "no-such-python"), recordedPython);
    assert.equal(mod.defaultPython({ HOME: home }), recordedPython, `never the former link (${unusable})`);
    assert.equal(await laneRefusal("git push backup main", repo, { guard: installedGuard, env: laneEnv }),
      mod.pythonMissing(recordedPython), `fail closed past a ${unusable} recorded link`);
    rmSync(recordedPython, { recursive: true, force: true });
    symlinkSync(realPython, recordedPython);
  }
  unlinkSync(recordedPython);
  unlinkSync(legacyPython);
  assert.equal(
    await laneRefusal("git push backup main", repo, { guard: installedGuard, env: laneEnv }),
    mod.pythonMissing(recordedPython),
    "the default interpreter is the recorded one, never python3 on PATH",
  );
  assert.equal(await laneRefusal("ls -la", repo, { guard: installedGuard, env: laneEnv }), undefined);
  assert.equal(await laneRefusal("git push backup main", repo, { guard: installedGuard, env: outsideEnv }), undefined);
  // A directory or a file without x at the link is no interpreter either: refused, never a
  // spawn error that allows.
  mkdirSync(recordedPython);
  assert.equal(
    await laneRefusal("git push backup main", repo, { guard: installedGuard, env: laneEnv }),
    mod.pythonMissing(recordedPython),
    "a directory at the link fails closed",
  );
  rmSync(recordedPython, { recursive: true });
  writeFileSync(recordedPython, "#!/bin/sh\nexit 0\n", { mode: 0o644 });
  assert.equal(
    await laneRefusal("git push backup main", repo, { guard: installedGuard, env: laneEnv }),
    mod.pythonMissing(recordedPython),
    "a file without x at the link fails closed",
  );
  assert.match(mod.pythonMissing(recordedPython), /restore the link alone: mkdir -p .* && ln -sfn /);
  // Outside a lane (a root session) nothing is refused, whatever is at the link: a coordinator is never locked out
  // of its bash tool, not even for a backgrounding `&` candidate.
  assert.equal(await laneRefusal("git push backup main", repo, { guard: installedGuard, env: outsideEnv }), undefined);
  assert.equal(await laneRefusal("sleep 1 &", repo, { guard: installedGuard, env: outsideEnv }), undefined);
  unlinkSync(recordedPython);

  // 6. System review regressions: fable-b #13 (`accept` prefilter) and carbon-b F13 (unnamed/pre-rename lanes).
  symlinkSync(realPython, recordedPython);
  // fable-b #13: `glab mr accept` must match the keyword prefilter and be refused by the guard inside a lane.
  assert.equal(matchesPrefilter("glab mr accept 1", true), true, "fable-b #13: prefilter must match `accept`");
  assert.equal(matchesPrefilter("glab mr accept 1", false), false, "coordinator prefilter skips `accept` without `&`");
  const acceptRefusal = await laneRefusal("glab mr accept 1", repo, { guard: installedGuard, env: laneEnv });
  assert.match(acceptRefusal ?? "", /the merge capability/, "fable-b #13: glab mr accept must be refused in a lane");

  // carbon-b F13: LOOMATIC_LANE_SHIMS and pre-rename DOTFILES_LANE* must count as a lane in lane-authority.ts
  // (fail closed on missing guard, and refuse gated commands through the real guard) and hide lane_wait in index.ts.
  const unnamedLaneEnvs = [
    ["LOOMATIC_LANE_SHIMS", { ...outsideEnv, LOOMATIC_LANE_SHIMS: "/tmp/fake-shims" }],
    ["DOTFILES_LANE", { ...outsideEnv, DOTFILES_LANE: "lane-old" }],
    ["DOTFILES_LANE_SHIMS", { ...outsideEnv, DOTFILES_LANE_SHIMS: "/tmp/fake-shims" }],
  ];
  const absentGuard = path.join(base, "absent-guard.py");
  for (const [label, envCase] of unnamedLaneEnvs) {
    assert.equal(inLane(envCase), true, `carbon-b F13: inLane must be true for ${label}`);
    assert.equal(
      await laneRefusal("gh pr merge 1", repo, { guard: absentGuard, env: envCase }),
      mod.guardProblem(absentGuard, mod.GUARD_ABSENT),
      `carbon-b F13: missing guard must fail closed for ${label}`,
    );
    const refusedUnnamed = await laneRefusal("gh pr merge 1", repo, { guard: installedGuard, env: envCase });
    assert.match(refusedUnnamed ?? "", /the merge capability/, `carbon-b F13: gh pr merge must be refused for ${label}`);
  }
  // index.ts: coordinator-only `lane_wait` must not register when LOOMATIC_LANE_SHIMS or DOTFILES_LANE* is set.
  const { registerHooks } = await import("node:module");
  registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "@earendil-works/pi-ai" || specifier === "@earendil-works/pi-coding-agent") {
        return { url: `stub://${specifier}`, shortCircuit: true };
      }
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url === "stub://@earendil-works/pi-ai") {
        return {
          format: "module",
          shortCircuit: true,
          source: "export const Type = { Object: () => ({}), Array: () => ({}), String: () => ({}), Number: () => ({}), Optional: (x) => x };",
        };
      }
      if (url === "stub://@earendil-works/pi-coding-agent") {
        return { format: "module", shortCircuit: true, source: "export const defineTool = (t) => t;" };
      }
      return nextLoad(url, context);
    },
  });
  const { default: registerCore } = await import(`${root}/pi/.pi/agent/packages/loomatic-core/index.ts`);
  const registeredTools = (envPatch) => {
    const saved = {};
    const keys = ["LOOMATIC_LANE", "LOOMATIC_LANE_SHIMS", "DOTFILES_LANE", "DOTFILES_LANE_SHIMS"];
    for (const k of keys) {
      saved[k] = process.env[k];
      delete process.env[k];
    }
    Object.assign(process.env, envPatch);
    const tools = [];
    try {
      registerCore({
        registerTool: (tool) => tools.push(tool.name),
        on: () => {},
        events: { emit: () => {} },
        sendMessage: () => {},
      });
    } finally {
      for (const k of keys) {
        if (saved[k] === undefined) delete process.env[k];
        else process.env[k] = saved[k];
      }
    }
    return tools;
  };
  assert.ok(registeredTools({}).includes("lane_wait"), "coordinator registers lane_wait");
  for (const [label, patch] of [
    ["LOOMATIC_LANE_SHIMS", { LOOMATIC_LANE_SHIMS: "/tmp/fake-shims" }],
    ["DOTFILES_LANE", { DOTFILES_LANE: "lane-old" }],
    ["DOTFILES_LANE_SHIMS", { DOTFILES_LANE_SHIMS: "/tmp/fake-shims" }],
  ]) {
    const tools = registeredTools(patch);
    assert.ok(!tools.includes("lane_wait"), `carbon-b F13: index.ts must not register lane_wait with ${label}`);
    assert.ok(tools.includes("job_wait"), `job_wait stays available with ${label}`);
  }
  unlinkSync(recordedPython);

  console.log("PASS test_pi_lane_authority.mjs");
} finally {
  if (prevHome === undefined) delete process.env.HOME;
  else process.env.HOME = prevHome;
  for (const [key, value] of Object.entries(prevLoomatic)) {
    if (value === undefined) delete process.env[key];
    else process.env[key] = value;
  }
  if (prevGitGlobal === undefined) delete process.env.GIT_CONFIG_GLOBAL;
  else process.env.GIT_CONFIG_GLOBAL = prevGitGlobal;
  rmSync(base, { recursive: true, force: true });
}
