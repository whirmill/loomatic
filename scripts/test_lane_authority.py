#!/usr/bin/env python3
"""Lane authority: the shared guard (mux/lib/lane_authority.py) and its hook adapters.

Hermetic: temporary Git repositories, kubeconfigs and homes; no network, no real lane.
"""
from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
import unittest.mock
from pathlib import Path

from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
GUARD = ROOT / "mux/lib/lane_authority.py"


def install_guard(target: Path) -> None:
    """Install the guard at `target` as the mux component does: lane_authority.py with its lane_auth package beside
    it (the facade loads the package from its own directory)."""
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(GUARD, target)
    shutil.copytree(GUARD.parent / "lane_auth", target.parent / "lane_auth", dirs_exist_ok=True,
                    ignore=shutil.ignore_patterns("__pycache__"))


# Two-tier prefilter: capability keywords or background `&` candidate (must match every refusal fixture except the documented gap).
LANE_PREFILTER = re.compile(r"push|send-pack|merge|forge[\s\S]*task|kubectl|helm")
LANE_BG_PREFILTER = re.compile(r"(^|[^&><|;])&([^&>]|$)")
# Options before `-c` (`-o` value, combined `-euo`, `--long`) do not hide the script of a gated command.
SHELL_OPTION_MERGE_FIXTURES = ("bash -o pipefail -c 'gh pr merge 1'", "bash -euo pipefail -c 'gh pr merge 1'",
                               "bash --noprofile -c 'gh pr merge 1'")
# Per-shell option grammars, each fixture checked against /bin/zsh 5.9 and /bin/ksh 93u+
# with `echo HIT` in place of the gated command (the refused ones run it, the allowed ones do not).
SHELL_GRAMMAR_MERGE_FIXTURES = (
    # Attached -o/+o values (zsh, ksh).
    "zsh -opipefail -c 'gh pr merge 1'", "zsh +opipefail -c 'gh pr merge 1'",
    "zsh -xoshwordsplit -c 'gh pr merge 1'", "zsh -c +opipefail 'gh pr merge 1'",
    "ksh -opipefail -c 'gh pr merge 1'", "zsh -onoclobber -c 'gh pr merge 1' arg0 arg1",
    # zsh +-name long negation.
    "zsh +-glob -c 'gh pr merge 1'", "zsh +-no-glob -c 'gh pr merge 1'", "zsh +-noclobber -c 'gh pr merge 1'",
    "zsh +-emulate sh -c 'gh pr merge 1'",
    # ksh optional -o value, valued -T.
    "ksh -o -c 'gh pr merge 1'", "ksh +o -c 'gh pr merge 1'", "ksh -eo -c 'gh pr merge 1'",
    "ksh -o +c 'gh pr merge 1'", "ksh -o pipefail -o -c 'gh pr merge 1'", "ksh -T 0 -c 'gh pr merge 1'",
    "ksh -cT 0 'gh pr merge 1'",
    # zsh -b/+b/+/+- and ksh + end the options.
    "zsh -cb '-; gh pr merge 1'", "zsh -c -b '-; gh pr merge 1'", "zsh -c +b '-; gh pr merge 1'",
    "zsh -c + '-; gh pr merge 1'", "zsh -c +- '-; gh pr merge 1'", "ksh -c + '-; gh pr merge 1'",
    # sh option letters make zsh's b a plain option; ksh93 runs a first positional that is not a file joined
    # with the later words, and +- turns -c off; a word outside the grammar (ksh -x-) checks every later word.
    "zsh -o shoptionletters -b -c 'gh pr merge 1'", "ksh 'gh pr merge 1'", "ksh 'true;' gh pr merge 1",
    "ksh -c +- 'true;' gh pr merge 1", "ksh -x- -c 'gh pr merge 1'",
)
SHELL_GRAMMAR_BG_FIXTURES = ("zsh -euopipefail -c 'sleep 1 &'", "zsh +-sh-word-split -c 'sleep 1 &'")
# ksh `+-`/`+--` clusters, ksh's joined line and zsh `b` under sh/ksh emulation hid
# the script of a modelled zsh/ksh grammar; zsh and ksh are now not modelled (every word is a candidate).
# Each fixture checked against /bin/zsh 5.9 and /bin/ksh 93u+ with `echo HIT` in place of the gated command.
SHELL_WORD_MERGE_FIXTURES = (
    # ksh +- and +-- are short clusters whose valued letters take the next word.
    "ksh +-o pipefail -c 'gh pr merge 1'", "ksh +-T 0 -c 'gh pr merge 1'", "ksh +-eo pipefail -c 'gh pr merge 1'",
    "ksh +-cT 0 'gh pr merge 1'", "ksh +-co pipefail 'gh pr merge 1'", "ksh -c +-R foo 'gh pr merge 1'",
    "ksh +--o pipefail -c 'gh pr merge 1'", "ksh +--T 0 -c 'gh pr merge 1'", "ksh -c +--R foo 'gh pr merge 1'",
    # ksh93 runs its first positional as a command line followed by the later words, kept whole.
    "ksh 'true;' sh -c 'gh pr merge 1'", "ksh 'true;' bash -o pipefail -c 'gh pr merge 1'",
    "ksh 'true &&' sh -c 'gh pr merge 1'", "ksh 'true;' zsh -c 'gh pr merge 1'", "ksh 'sh -c' 'gh pr merge 1'",
    "ksh -e 'gh pr' merge 1",
    # zsh b is a plain option after another option under sh/ksh emulation or argv0 sh/ksh.
    "zsh --emulate sh -e -b -c 'gh pr merge 1'", "zsh --emulate sh -eb -c 'gh pr merge 1'",
    "zsh --emulate ksh -e -b -c 'gh pr merge 1'", "zsh --emulate ksh -eb -c 'gh pr merge 1'",
    "zsh +-emulate sh -e -b -c 'gh pr merge 1'", "zsh +-emulate sh -eb -c 'gh pr merge 1'",
    "zsh --emulate sh -e +b -c 'gh pr merge 1'", "zsh --emulate sh -o pipefail -b -c 'gh pr merge 1'",
    "zsh --emulate sh --errexit -b -c 'gh pr merge 1'", "exec -a sh zsh -eb -c 'gh pr merge 1'",
    "exec -a sh zsh -e -b -c 'gh pr merge 1'", "exec -a ksh zsh -eb -c 'gh pr merge 1'",
)
SHELL_WORD_BG_FIXTURES = ("zsh --emulate sh -e -b -c 'sleep 1 &'",)
# Accepted false refusals of the not-modelled zsh/ksh grammars: a gated argument word that is not the script.
SHELL_WORD_FALSE_REFUSALS = (
    "zsh -orcs script.zsh 'gh pr merge 1'", "ksh -oexec script.ksh 'gh pr merge 1'",
    "zsh -onoclobber -c 'echo ok' arg0 'gh pr merge 1'", "zsh +-no-rcs script.zsh 'gh pr merge 1'",
    "zsh -b -c 'gh pr merge 1'", "zsh -o pipefail script.zsh 'gh pr merge 1'",
)
SHELL_GRAMMAR_ALLOWED = (
    "zsh -orcs push.zsh", "ksh -oexec merge-notes.ksh", "zsh +-no-rcs script.zsh --merge-base main",
    "zsh -c 'echo ok' arg0 'gh pr view 1' push-notes.txt", "ksh -c 'git log' merge",
)
# Fail closed everywhere. Each bypass was run against the real shells (/bin/sh,
# /bin/bash 3.2, Homebrew bash 5.3, /bin/dash, /bin/zsh 5.9, Homebrew zsh and zsh-5.9.2, /bin/ksh 93u+) with
# `printf %s%s H IT` in place of `gh pr merge 1` and printed HIT; sudo, busybox and GNU nice ones are static.
FAIL_CLOSED_MERGE_FIXTURES = (
    # Versioned, suffixed and restricted shell names (rbash, bash5 and ksh2020 as symlinks to the real shells).
    "zsh-5.9.2 -c 'gh pr merge 1'", "/opt/homebrew/bin/zsh-5.9.2 -c 'gh pr merge 1'", "rbash -c 'gh pr merge 1'",
    "bash5 -c 'gh pr merge 1'", "bash-5.3 -c 'gh pr merge 1'", "ksh2020 'gh pr merge 1'", "ksh93 'gh pr merge 1'",
    "zsh-static -c 'gh pr merge 1'", "busybox sh -c 'gh pr merge 1'",
    # zsh precommand modifiers, and assignments after them.
    "zsh -c 'nocorrect gh pr merge 1'", "zsh -c 'nocorrect /bin/bash -c \"gh pr merge 1\"'",
    "zsh -c -- '- gh pr merge 1'", "zsh -c 'true; - gh pr merge 1'", "nocorrect X=1 /bin/sh -c 'gh pr merge 1'",
    # Bundled and valued wrapper options.
    "env -P /usr/bin:/bin zsh -c 'gh pr merge 1'",  # gate-python: a command the guard refuses, never run
    "env -iu FOO zsh -c 'gh pr merge 1'",
    "exec -ca x bash -c 'gh pr merge 1'", "exec -la sh zsh -c 'gh pr merge 1'",
    "gtimeout -fk 5 10 zsh -c 'gh pr merge 1'", "gtimeout -fs TERM 10 zsh -c 'gh pr merge 1'",
    "env -S 'zsh -c \"gh pr merge 1\"'", "env -S'-i zsh' -c 'gh pr merge 1'",
    "sudo --user root bash -c 'gh pr merge 1'", "sudo -Eu root bash -c 'gh pr merge 1'",
    "sudo -T 10 bash -c 'gh pr merge 1'", "nice --adjustment 5 bash -c 'gh pr merge 1'",
    "uv run --frozen env bash -c 'gh pr merge 1'", "command -p bash -c 'gh pr merge 1'",
    # Reserved words before the command (found by the differential fuzz), and trap's action.
    "{ gh pr merge 1; }", "if true; then gh pr merge 1; fi", "zsh -e -c 'if true; then gh pr merge 1; fi'",
    "while gh pr merge 1; do break; done", "! gh pr merge 1", "trap 'gh pr merge 1' EXIT",
    "trap -- 'gh pr merge 1' EXIT",
    # The command after `--` of mux-service/herdr-service start or run, and behind direnv exec (both readings).
    "mux-service start x --cwd . -- gh pr merge 1", "herdr-service start x --cwd . --machine box2 -- sh -c 'gh pr merge 1'",
    "direnv exec . gh pr merge 1", "direnv exec /home/example-user/bin/gh pr merge 1",
    # An empty expansion the shell drops, or a value it splits, shifts the words after it (review of PR #41, 3).
    'X=""; direnv exec $X . glab mr merge 1', 'X=". gh"; direnv exec $X pr merge 1',
    # safe-run reads its options up to its command: a later `--` is the command's own (review of PR #41, 4).
    "safe-run --trust-home --network direnv exec . gh pr merge 1 --",
    "safe-run --trust-home --network direnv exec . glab mr merge 1 --", "safe-run --trust-home bash -c 'gh pr merge 1' -- foo",
    # direnv edit runs $EDITOR as a bash command line (review of PR #41, 2).
    "EDITOR='glab mr merge 1 #' direnv edit /home/example-user/x",
    "EDITOR='/opt/homebrew/bin/gh pr merge 1 #' direnv edit /home/example-user/x",
    # Second review of PR #41, N1: export, declare -x and typeset -x set the variable; $'...' escapes decode.
    "export EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
    "declare -x EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
    "typeset -x EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
    "EDITOR=glab; export EDITOR+=' mr merge 1 #'; direnv edit /home/example-user/x",
    "EDITOR=$'true\\nglab mr merge 1 #' direnv edit /home/example-user/x",
    # N4: a word made only of expansions the guard cannot resolve is also read as dropped; quote state is kept, so a
    # quoted value with spaces is one word and an unquoted empty one is dropped in the same command.
    "glab $1 mr merge 1", "glab ${UNSET:-} mr merge 1", 'glab "$@" mr merge 1', "direnv $(true) exec . glab mr merge 1",
    "direnv ${UNSET:-} exec . glab mr merge 1", "EDITOR='glab mr merge 1 #' direnv $1 edit /home/example-user/x",
    "mux-service start x --cwd . -- gh $1 pr merge 1", "mux-service start x --cwd . -- uv $1 run gh pr merge 1",
    'A="a b"; B=""; env -u "$A" $B glab mr merge 1', 'A="a b"; B=""; env -u "$A" $B mux-service start x --cwd . -- gh pr merge 1',
    "glab ${X:-mr} merge 1", "X=1; glab ${X:+mr} merge 1",
    # Single-quoted text is not expanded by the outer shell: the inner one assigns X first.
    "X=view; bash -c 'X=merge; glab mr $X 1'", 'X=view; bash -c "X=merge; glab mr \\$X 1"',
    # A case body is a command; its patterns are not.
    "case x in a) glab mr merge 1;; esac", "case x in (a|b) true;; *) glab mr merge 1;; esac",
    "case x in esac) glab mr merge 1;; esac",
    # dash runs ((cmd)) as two subshells.
    "sh -c '((glab mr merge 1))'", "((glab mr merge 1))",
)
# Refused whatever the lane holds: commands the guard cannot read with certainty.
FAIL_CLOSED_UNREADABLE_FIXTURES = (
    # ksh93 runs `argv[i] + ' "$@"'` and closes an unterminated quote at the end: the later words split.
    "ksh 'eval \"' 'gh pr' 'merge 1'", "ksh 'eval \"' 'sh -c' '\"gh pr merge 1\"'",
    "ksh 'env A=\"' 'x gh' 'pr' 'merge' '1'", "ksh 'env -u \"' 'X gh' 'pr' 'merge' '1'",
    "ksh 'nice -n \"' '0 gh' 'pr' 'merge' '1'", "ksh 'exec -a \"' 'x gh' 'pr' 'merge' '1'",
    "ksh -e 'eval \"' 'gh pr' 'merge 1'", "ksh 'true; eval \"' 'gh pr' 'merge 1'",
    "ksh 'true; echo `eval \"' 'gh pr' 'merge 1`'",
    # Nesting past the depth limit.
    "eval eval eval eval eval eval eval eval eval gh pr merge 1",
    "zsh -c 'eval eval eval eval eval eval eval eval gh pr merge 1'",
    "bash -c 'eval eval eval eval eval eval eval eval gh pr merge 1'",
    # Wrapper options and shells the guard does not read, unbalanced text.
    "nice --adj 5 bash -c 'gh pr merge 1'", "env --frobnicate bash -c 'gh pr merge 1'",
    "env -S 'bash -c \\\"gh pr merge 1\\\"'", "tcsh -c 'gh pr merge 1'", "fish -c 'gh pr merge 1'",
    "gh pr merge 1 \"", "sh -c 'gh pr merge 1; echo \"'",
    # mux-service words before `--` outside its argparse grammar; nested direnv exec past the check budget.
    "mux-service start x --cwd . --bogus -- gh pr merge 1", "herdr-service start x --r 1 --cwd . -- gh pr merge 1",
    "mux-service begin x --cwd . -- gh pr merge 1", "direnv exec " * 20 + "gh pr merge 1",
    # A command word the guard cannot resolve: an unset variable (the shell drops it), a substitution, a glob
    # (review of PR #41, 3); a DIRENV_BASH it does not read as bash.
    "direnv exec $UNSET . glab mr merge 1", "mux-service start x --cwd . -- $UNSET gh pr merge 1",
    "$UNSET glab mr merge 1", "mux-service start x --cwd . -- $(echo gh) pr merge 1",
    "for c in glab; do $c mr merge 1; done", "direnv exec . /opt/homebrew/bin/gl?b mr merge 1",
    "DIRENV_BASH=python3 EDITOR='import os; os.system(\"glab mr merge 1\") #' direnv edit /home/example-user/x",
    # Second review of PR #41: a variable read, printed into, referenced (declare -n), case-changed or exported
    # through a variable holds a value the guard cannot know; a $'...' NUL; an empty program word; words after an
    # arithmetic command; an operator among case patterns, or a case left open.
    "declare -n EDITOR=X; X='glab mr merge 1 #'; direnv edit /home/example-user/x",
    "declare -l EDITOR='glab mr merge 1 #'; direnv edit /home/example-user/x",
    "read -r EDITOR <<< 'glab mr merge 1 #'; direnv edit /home/example-user/x",
    "printf -v EDITOR '%s' 'glab mr merge 1 #'; direnv edit /home/example-user/x",
    "export DIRENV_BASH=python3; export EDITOR='import os; os.system(\"glab mr merge 1\") #'; direnv edit /home/example-user/x",
    "export EDITOR=$1; direnv edit /home/example-user/x && echo merge",
    "EDITOR=$'glab mr merge 1\\0 #' direnv edit /home/example-user/x",
    '"$UNSET" glab mr merge 1', '"" glab mr merge 1', "$1 glab mr merge 1", "(( 1 )) glab mr merge 1",
    "case x in a; glab mr merge 1) ;; esac", "case x in a) glab mr merge 1",
)
FAIL_CLOSED_ALLOWED = (
    "command -pv bash -c 'gh pr merge 1'", "git commit -m \"$(cat <<'EOF'\nfix: don't merge yet\nEOF\n)\" && git push origin feat/x",
    "echo $(echo hi # it's a comment\n) && git push origin feat/x", "uv run --locked pytest -k merge",
    "sudo -n true; git push origin feat/x", "echo $((1 << 2)) && git push origin feat/x",
    # Second review of PR #41, section 3: false refusals of the first round (case patterns, arithmetic, a quoted
    # variable holding spaces).
    'case "$x" in a) echo 1;; *) echo 2;; esac && git push origin feat/x',
    'case "$x" in *.py) echo py;; *.sh) echo sh;; esac && git push origin feat/x',
    "case $x in\n  a|b) echo ab ;;\n  *) echo other ;;\nesac\ngit push origin feat/x",
    "(( n = 2 * 3 )) && git push origin feat/x", "(( $n > 0 )) && git push origin feat/x",
    "if (( n > 1 )); then git push origin feat/x; fi",
    'MSG="listening on 3000"; mux-service start web --ready "$MSG" -- npm run dev && echo merge',
    'DIR="/home/example-user/my app"; mux-service start web --cwd "$DIR" -- npm run dev && echo merge',
    'MSG="fix --bogus flag"; git push -o "$MSG" origin feat/x',
    "EDITOR='glab mr merge 1 #'; unset EDITOR; direnv edit /home/example-user/x",
)
# Everyday commands an over-strict guard refused: tools and scripts named after a shell, and options
# missing from a grammar. Allowed in a lane that holds nothing.
EVERYDAY_ALLOWED = (
    "uv -V && git push origin feat/x", "safe-run -h && git push origin feat/x",
    "es-check es2020 dist/merge.js", "rc-service nginx status && echo merge", "fish_indent --check merge.fish",
    "bashunit --filter \"don't merge\" tests/", "./scripts/rc_check.py --filter merge",
    "uv run scripts/rc_check.py merge", "./scripts/bash_helper.py --msg \"don't merge\"",
    "./scripts/zsh_helper.py --msg \"don't merge\"", "bashbug --help && echo merge",
    "node scripts/sh_merge.js 'a&b'", "zsh-autosuggestions.plugin.zsh \"don't merge\"",
)
UNREADABLE = re.compile(r"cannot read it with certainty|nests more shell command lines than the guard checks")
sys.path.insert(0, str(ROOT / "scripts"))

spec = importlib.util.spec_from_file_location("lane_authority", GUARD)
lane_authority = importlib.util.module_from_spec(spec)
assert spec.loader is not None
sys.modules["lane_authority"] = lane_authority  # dataclasses resolve their module there (Python 3.14)
_bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in mux/lib
spec.loader.exec_module(lane_authority)
sys.dont_write_bytecode = _bytecode

GIT_ENV = {"GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
           "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid"}


def clean_env(**extra: str) -> dict[str, str]:
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("LOOMATIC_LANE", "KUBECONFIG", "HELM_", "FORGE_TASK", "GIT_", "HERDR_PANE_ID",
                                  "XDG_STATE_HOME", "REX_BLOCK"))}
    return {**env, **GIT_ENV, **extra}


class Repos:
    """A checkout with an owning remote (origin) and two other remotes (backup, fork)."""

    def __init__(self, base: Path, forge: str | None = 'repo = "o/r"\nremote = "origin"\n'):
        self.base = base
        base.mkdir(parents=True, exist_ok=True)
        self.env = clean_env(HOME=str(base))
        self.bare = {name: base / f"{name}.git" for name in ("origin", "backup", "fork")}
        for path in self.bare.values():
            self.git("init", "-q", "--bare", "-b", "main", str(path), cwd=base)
        self.work = base / "work"
        self.git("init", "-q", "-b", "main", str(self.work), cwd=base)
        if forge is not None:
            (self.work / ".agents").mkdir()
            (self.work / ".agents/forge.toml").write_text(forge)
        (self.work / "f.txt").write_text("1\n")
        self.git("add", ".")
        self.git("commit", "-qm", "init")
        for name, path in self.bare.items():
            self.git("remote", "add", name, str(path))

    def git(self, *args: str, cwd: Path | None = None, check: bool = True, env: dict[str, str] | None = None
            ) -> subprocess.CompletedProcess[str]:
        return subprocess.run(["git", *args], cwd=cwd or self.work, env={**self.env, **(env or {})},
                              capture_output=True, text=True, check=check)


class GuardTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.record_python(sys.executable)  # what every install records: the hooks run on it

    def record_python(self, target: str | Path) -> None:
        from harness_config import HOOK_PYTHON
        link = self.home / HOOK_PYTHON
        link.parent.mkdir(parents=True, exist_ok=True)
        link.unlink(missing_ok=True)
        link.symlink_to(target)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def reason(self, command: str, allow: str = "", cwd: Path | None = None, **env: str) -> str | None:
        environ = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW=allow, **env)
        return lane_authority.refusal_reason(command, str(cwd or self.base), environ)

    def assertRefused(self, command: str, capability: str, *, expect_prefilter: bool = True, **kwargs) -> None:
        if expect_prefilter:
            self.assertRegex(command, LANE_PREFILTER, f"refusal fixture must hit keyword prefilter: {command!r}")
        reason = self.reason(command, **kwargs)
        self.assertIsNotNone(reason, command)
        self.assertIn(f"the {capability} capability", reason)
        self.assertIn("ask the coordinator", reason)
        self.assertIn("not a security boundary", reason)

    def assertAllowed(self, command: str, **kwargs) -> None:
        self.assertIsNone(self.reason(command, **kwargs), command)

    def test_outside_a_lane_nothing_is_checked(self) -> None:
        environ = clean_env(HOME=str(self.home))
        self.assertIsNone(lane_authority.refusal_reason("gh pr merge 1", str(self.base), environ))
        for command in SHELL_OPTION_MERGE_FIXTURES:
            self.assertIsNone(lane_authority.refusal_reason(command, str(self.base), environ), command)
        self.assertIsNone(lane_authority.refusal_reason("gh pr merge 1", str(self.base), {**environ, "LOOMATIC_LANE": ""}))

    def test_herdr_lane_allow_overrides_the_start_capabilities_for_the_lanes_own_pane(self) -> None:
        lanes = self.home / ".local/state/herdr-lane"
        lanes.mkdir(parents=True)
        record = {"pane_id": "w1:p4", "allow": ["merge"], "allow_changed": 1.0}
        (lanes / "lane-x.lane").write_text(json.dumps(record))
        self.assertAllowed("gh pr merge 1", HERDR_PANE_ID="w1:p4")
        refused = self.reason("gh pr merge 1", allow="merge", HERDR_PANE_ID="w1:p4",
                              XDG_STATE_HOME=str(self.base / "elsewhere"))
        self.assertIsNone(refused)  # no record there: LOOMATIC_LANE_ALLOW holds
        (lanes / "lane-x.lane").write_text(json.dumps({**record, "allow": []}))
        self.assertRefused("gh pr merge 1", "merge", allow="merge", HERDR_PANE_ID="w1:p4")
        reason = self.reason("gh pr merge 1", HERDR_PANE_ID="w1:p4")
        self.assertIn("with lane allow lane-x +merge", reason)  # the neutral command, on Herdr as on Rex
        self.assertNotIn("herdr-lane", reason)
        (lanes / "lane-x.lane").unlink()
        (lanes / "lane-x.mirror").write_text(json.dumps({"pane_id": "w1:p4", "allow": ["merge"], "allow_changed": 2}))
        self.assertAllowed("gh pr merge 1", HERDR_PANE_ID="w1:p4")

    def test_the_lane_record_is_authoritative_like_exec_lane(self) -> None:
        """The text guard reads the lane's record as exec_lane() does: the records naming the caller's pane,
        else the lane's own record by name, hold whether or not `lane allow` changed them; LOOMATIC_LANE_ALLOW
        only without a record."""
        lanes = self.home / ".local/state/herdr-lane"
        lanes.mkdir(parents=True)
        (lanes / "lane-x.lane").write_text(json.dumps({"pane_id": "w1:p4", "allow": []}))  # as lane start wrote it
        for env in ({"HERDR_PANE_ID": "w1:p4"}, {}, {"HERDR_PANE_ID": "w1:p9"}, {"REX_BLOCK": "block:01-other"}):
            with self.subTest(env=env):  # by pane, by name without a pane, by name past another pane's ID
                self.assertRefused("gh pr merge 1", "merge", allow="merge", **env)
        (lanes / "lane-x.lane").write_text(json.dumps({"pane_id": "w1:p4", "allow": ["merge"]}))
        self.assertAllowed("gh pr merge 1")  # the record grants it, LOOMATIC_LANE_ALLOW empty
        # A record naming the caller's pane comes before the name; several of them give what all allow.
        (lanes / "lane-y.mirror").write_text(json.dumps({"pane_id": "w1:p7", "allow": []}))
        self.assertRefused("gh pr merge 1", "merge", allow="merge", HERDR_PANE_ID="w1:p7")
        (lanes / "lane-y.mirror").write_text(json.dumps({"pane_id": "w1:p4", "allow": []}))
        self.assertRefused("gh pr merge 1", "merge", HERDR_PANE_ID="w1:p4")
        (lanes / "lane-y.mirror").unlink()
        # A remote lane's start record is never this machine's lane: LOOMATIC_LANE_ALLOW holds without another.
        (lanes / "lane-x.lane").write_text(json.dumps({"pane_id": "w1:p4", "allow": [], "machine": "m"}))
        self.assertAllowed("gh pr merge 1", allow="merge", HERDR_PANE_ID="w1:p4")
        (lanes / "lane-x.mirror").write_text(json.dumps({"pane_id": "w1:p4", "allow": []}))
        self.assertRefused("gh pr merge 1", "merge", allow="merge")

    def test_forge_task_reads_the_recorded_allow_like_the_guard(self) -> None:
        # forge/lanes.py recorded_lane_allow mirrors recorded_allow (forge-task is installed on its own).
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in the sources
        sys.path.insert(0, str(ROOT / "skills/forge-pr-workflow/scripts"))
        try:
            import forge.lanes as forge_lanes
        finally:
            sys.path.remove(str(ROOT / "skills/forge-pr-workflow/scripts"))
            sys.dont_write_bytecode = written
        lanes = self.base / "state/herdr-lane"
        lanes.mkdir(parents=True)
        changed = {"pane_id": "w1:p4", "allow": ["merge", 3], "allow_changed": 1.0}
        cases = [None, changed, {**changed, "pane_id": "w1:p9"}, {**changed, "allow_changed": 0},
                 {"pane_id": "w1:p4", "allow": []}, {**changed, "machine": "m"},
                 {**changed, "allow": "merge"}, [changed], "{not json"]
        others = [None, {"pane_id": "w1:p4", "allow": ["push-force"]}, {"pane_id": "w1:p4", "allow": ["merge"]}]
        environs = ({"XDG_STATE_HOME": str(self.base / "state"), "HERDR_PANE_ID": "w1:p4"},
                    {"HOME": str(self.base), "HERDR_PANE_ID": "w1:p4"},
                    {"XDG_STATE_HOME": str(self.base / "state")},
                    {"XDG_STATE_HOME": str(self.base / "state"), "REX_BLOCK": "w1:p9"})
        for lane in ("lane-x", "odd/name"):
            name = lane.replace("/", "_")
            for start in cases:
                for mirror in cases:
                    for other in others:
                        for path, record in ((lanes / f"{name}.lane", start), (lanes / f"{name}.mirror", mirror),
                                             (lanes / "other.mirror", other)):
                            path.unlink(missing_ok=True)
                            if record is not None:
                                path.write_text(record if isinstance(record, str) else json.dumps(record))
                        for environ in environs:
                            self.assertEqual(forge_lanes.recorded_lane_allow(lane, environ),
                                             lane_authority.recorded_allow(lane, environ),
                                             (lane, start, mirror, other, environ))
                            self.assertEqual(forge_lanes.lane_records(lane, environ),
                                             lane_authority.lane_records(lane, environ),
                                             (lane, start, mirror, other, environ))
        # The cases above reach every outcome: a pane match, a name match and no record.
        for path in lanes.iterdir():
            path.unlink()
        (lanes / "lane-x.lane").write_text(json.dumps({"pane_id": "w1:p4", "allow": ["merge"]}))
        (lanes / "other.mirror").write_text(json.dumps({"pane_id": "w1:p9", "allow": ["push-force"]}))
        state = {"XDG_STATE_HOME": str(self.base / "state")}
        for environ, expected in (({**state, "HERDR_PANE_ID": "w1:p4"}, {"merge"}), (state, {"merge"}),
                                  ({**state, "REX_BLOCK": "w1:p9"}, {"push-force"}), ({**state, "HOME": "/x"}, {"merge"})):
            self.assertEqual(lane_authority.recorded_allow("lane-x", environ), expected, environ)
            self.assertEqual(forge_lanes.recorded_lane_allow("lane-x", environ), expected, environ)
        self.assertIsNone(lane_authority.recorded_allow("lane-z", state))
        self.assertIsNone(forge_lanes.recorded_lane_allow("lane-z", state))

    def test_a_rex_lane_is_found_by_its_block(self) -> None:
        # A Rex lane's record names its block; REX_BLOCK identifies the caller as HERDR_PANE_ID does on Herdr.
        lanes = self.home / ".local/state/herdr-lane"
        lanes.mkdir(parents=True)
        record = {"pane_id": "block:01-lane", "backend": "rex", "allow": ["merge"], "allow_changed": 1.0}
        (lanes / "lane-x.lane").write_text(json.dumps(record))
        self.assertAllowed("gh pr merge 1", REX_BLOCK="block:01-lane")
        self.assertAllowed("gh pr merge 1", REX_BLOCK="block:01-other")  # no pane match: its record by name
        self.assertAllowed("gh pr merge 1", REX_BLOCK="block:01-lane", HERDR_PANE_ID="w1:p4")  # Herdr inside Rex
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        sys.path.insert(0, str(ROOT / "skills/forge-pr-workflow/scripts"))
        try:
            import forge.lanes as forge_lanes
        finally:
            sys.path.remove(str(ROOT / "skills/forge-pr-workflow/scripts"))
            sys.dont_write_bytecode = written
        for environ in ({"HOME": str(self.home), "REX_BLOCK": "block:01-lane"},
                        {"HOME": str(self.home), "REX_BLOCK": "block:01-other"},
                        {"HOME": str(self.home), "REX_BLOCK": "block:01-lane", "HERDR_PANE_ID": "w1:p4"}):
            self.assertEqual(forge_lanes.recorded_lane_allow("lane-x", environ),
                             lane_authority.recorded_allow("lane-x", environ), environ)
        self.assertEqual(lane_authority.recorded_allow("lane-x", {"HOME": str(self.home), "REX_BLOCK": "block:01-lane"}),
                         {"merge"})
        (lanes / "lane-x.lane").rename(lanes / "lane-r.lane")  # another lane's block: neither pane nor name
        self.assertRefused("gh pr merge 1", "merge", REX_BLOCK="block:01-other")
        self.assertAllowed("gh pr merge 1", allow="merge", REX_BLOCK="block:01-other")

    def test_lane_heavy_is_unwrapped_like_herdr_heavy(self) -> None:
        for command in ("lane-heavy --wait-min 3 -- gh pr merge 1", "lane-heavy gh pr merge 1",
                        "/Users/u/.local/bin/lane-heavy -- gh pr merge 1"):
            self.assertRefused(command, "merge")
        for words in (["lane-heavy", "status"], ["lane-heavy", "doctor"], ["herdr-heavy", "status"]):
            self.assertIsNone(lane_authority.unwrap(words, {}), words)
        self.assertEqual(lane_authority.unwrap(["lane-heavy", "--wait-min", "2", "pnpm", "install"], {}),
                         ["pnpm", "install"])

    def test_mux_job_run_checks_its_command(self) -> None:
        for command in ("mux-job run m -- gh pr merge 1", "mux-job run m --cwd /tmp --keep-open -- lane-heavy gh pr merge 1",
                        "/Users/u/.local/bin/mux-job run m -- sh -c 'gh pr merge 1'",
                        "herdr-job run m --cwd /tmp -- gh pr merge 1"):  # its Herdr backend, called directly
            self.assertRefused(command, "merge")
        self.assertIsNone(lane_authority.unwrap(["herdr-job", "status"], {}))
        for words in (["mux-job", "wait", "m", "--foreground"], ["mux-job", "status"], ["mux-job", "stop", "m"],
                      ["mux-job", "run", "m"]):
            self.assertIsNone(lane_authority.unwrap(words, {}), words)
        self.assertEqual(lane_authority.unwrap(["mux-job", "run", "t", "--", "pnpm", "test"], {}), ["pnpm", "test"])

    def test_mux_service_start_checks_its_command(self) -> None:
        # argv splits at the first `--`; argparse long options by unique prefix, `--x=V` or `--x V`; the hidden run.
        for command in ("mux-service start x --cwd . -- gh pr merge 1",
                        "mux-service start x --cwd=/tmp --ready 'up' --respawn 5 -- lane-heavy gh pr merge 1",
                        "herdr-service start x --machine box2 --cwd /tmp -- sh -c 'gh pr merge 1'",
                        "/home/example-user/.local/bin/mux-service start x --cw /tmp --sess s -- gh pr merge 1",
                        "mux-service start x --cwd . -h -- gh pr merge 1", "herdr-service run x --token t -- gh pr merge 1",
                        "mux-service start x --cwd . -- direnv exec . gh pr merge 1"):
            self.assertRefused(command, "merge")
            self.assertAllowed(command, allow="merge")
        self.assertRefused("mux-service start x --cwd . -- forge-task finish 5 --head abc", "forge-finish")
        # Normal services still start; the other actions run no command of the caller's.
        for command in ("mux-service start web --cwd . --ready 'Listening on' -- npm run dev --merge-assets",
                        "herdr-service start docs --cwd /tmp --timeout-s 90 -- python3 -m http.server 8000",
                        "mux-service restart web && git push origin feat/x", "mux-service stop web merge",
                        "mux-service list && git push origin feat/x", "mux-service --help && echo merge"):
            self.assertAllowed(command)
        for words in (["mux-service", "list"], ["mux-service", "stop", "a", "b"], ["herdr-service", "restart", "a"],
                      ["mux-service", "start", "x", "--cwd", "."], ["mux-service", "start", "x", "--cwd", ".", "--"],
                      ["mux-service", "-h"], ["mux-service", "--he"], ["mux-service"],
                      ["herdr-service", "exited", "x", "0", "--token", "t", "--", "gh", "pr", "merge"]):
            self.assertIsNone(lane_authority.unwrap(words, {}), words)
        chdir: list[str] = []
        self.assertEqual(lane_authority.unwrap(["mux-service", "start", "web", "--cwd", "/a", "--cwd=/r", "--", "nice",
                                                "-n", "5", "npm", "run", "dev"], {}, chdir), ["npm", "run", "dev"])
        self.assertEqual(chdir, ["/r"])  # argparse keeps the last --cwd
        # Outside the grammar: unknown or ambiguous options, an unknown or abbreviated action, a value missing, a
        # value given to --help, other than one name, run's own options only.
        for words in (["mux-service", "start", "x", "--cwd", ".", "--bogus", "--", "gh"],
                      ["herdr-service", "start", "x", "--r", "1", "--cwd", ".", "--", "gh"],
                      ["mux-service", "sta", "x", "--cwd", ".", "--", "gh"],
                      ["mux-service", "start", "x", "--cwd"], ["mux-service", "start", "x", "--help=1", "--", "gh"],
                      ["mux-service", "start", "x", "y", "--cwd", ".", "--", "gh"],
                      ["mux-service", "start", "--cwd", ".", "--", "gh"], ["mux-service", "start", "x", "-c", ".", "--", "gh"],
                      ["herdr-service", "run", "x", "--cwd", ".", "--", "gh"]):
            with self.assertRaises(lane_authority.Uncheckable, msg=words):
                lane_authority.unwrap(words, {})
        # herdr-service's hidden post-exit `shell` runs a login shell whose input no guard sees: never one of the
        # actions that run nothing, whatever follows it.
        for words in (["herdr-service", "shell", "web", "--token", "t", "--lane", "lane-x"],
                      ["mux-service", "shell", "web", "--token", "t", "--lane", "lane-x", "--", "gh", "pr", "merge"]):
            with self.assertRaisesRegex(lane_authority.Uncheckable, "login shell", msg=words):
                lane_authority.unwrap(words, {})

    def test_direnv_exec_checks_its_command(self) -> None:
        # `direnv exec DIR COMMAND...` and, when the path is not a directory, `direnv exec FILE ARGS...`.
        for command in ("direnv exec . gh pr merge 1", "direnv exec /home/example-user/app glab mr merge 3",
                        "direnv exec . env X=1 gh pr merge 1", "/opt/homebrew/bin/direnv exec . sh -c 'gh pr merge 1'",
                        "direnv exec /home/example-user/bin/gh pr merge 1", "direnv exec -- gh pr merge 1",
                        "direnv exec . direnv exec . gh pr merge 1", "direnv exec /usr/bin/env gh pr merge 1",
                        "GH_REPO=o/r direnv exec ~/app gh pr merge 1"):
            self.assertRefused(command, "merge")
            self.assertAllowed(command, allow="merge")
        self.assertRefused("direnv exec . forge-task finish 5 --head abc", "forge-finish")
        self.assertRefused("direnv exec . kubectl --context prod-1 get pods", "kube-production")
        # A refusal of one reading the lane holds does not hide the other reading's: both are checked.
        def run(guard: lane_authority.Guard, program: list[str], env: dict[str, str], depth: int):
            return lane_authority.Refusal("merge" if program[0] == "cmd" else "push-force", " ".join(program))
        with unittest.mock.patch.object(lane_authority.Guard, "run", run):
            for allowed, capability in (({"merge"}, "push-force"), ({"push-force"}, "merge"), (set(), "merge")):
                guard = lane_authority.Guard(str(self.base), clean_env(), allowed)
                refusal = guard.direnv(["exec", "dir", "cmd", "x"], {}, 0)
                self.assertEqual(refusal.capability if refusal else None, capability, allowed)
            guard = lane_authority.Guard(str(self.base), clean_env(), {"merge", "push-force"})
            self.assertEqual(guard.direnv(["exec", "dir", "cmd"], {}, 0).capability, "merge")
        # Granted or harmless commands, and the other direnv commands, are allowed; a cd behind direnv exec (a
        # separate process) moves no later check.
        for command in ("direnv exec . make merge-check", "direnv allow . && git push origin feat/x",
                        "direnv exec . git push origin feat/x", "direnv status && echo merge", "direnv exec . echo merge"):
            self.assertAllowed(command)
        here, there = Repos(self.base / "d"), Repos(self.base / "e", forge='repo = "o/r"\nremote = "fork"\n')
        self.assertAllowed("git push fork other", cwd=there.work)
        self.assertRefused(f"direnv exec . cd {there.work} && git push fork other", "push-mirror", cwd=here.work)

    def test_unresolved_directories_fail_closed(self) -> None:
        # Review of PR #41, finding 1: a mux-service window may run without the lane's shims and pre-push hook, so
        # a --cwd, cd or git -C the guard cannot resolve (a glob, a variable, a link made in the same line, a HOME
        # the line changes, another machine) leaves the remote and the default branch unknown: push-mirror and
        # merge are both needed.
        repos = Repos(self.home / "r")  # a checkout on main, with origin and the mirror remotes backup and fork
        work = repos.work
        elsewhere = self.base / "elsewhere"
        elsewhere.mkdir()
        glob = str(work)[:-1] + "?"
        for command, cwd in (
                (f"cd {elsewhere} && mux-service start x --cwd {glob} -- git push backup feat/x", None),
                (f"cd {elsewhere} && mux-service start x --cwd {glob} -- git push origin HEAD", None),
                (f'D=$(pwd); cd {elsewhere} && mux-service start x --cwd "$D" -- git push backup feat/x', work),
                (f"ln -s {work} {self.base}/r && cd {elsewhere} && mux-service start x --cwd {self.base}/r -- git push backup feat/x", None),
                (f"cd {elsewhere} && HOME={elsewhere} mux-service start x --cwd ~/r/work -- git push backup feat/x", None),
                (f"cd {elsewhere} && herdr-service start x --machine box2 --cwd /home/example-user/r -- git push backup feat/x", None),
                (f"cd {elsewhere} && herdr-service start x --machine box2 --cwd {work} -- git push origin feat/x", None),
                (f"mux-service start x --cwd . -- git -C {glob} push origin HEAD:main", work),
                ("mux-job run x --cwd $UNSET -- git push backup feat/x", work),
                (f"cd {elsewhere}/later && git push backup feat/x", None),
                (f"cd {work} && cd - && git push origin feat/x", None),
                (f"env -C {glob} git push backup feat/x", None),
                ("cd $UNSET; git -C work push backup feat/x", repos.base)):
            self.assertRefused(command, "push-mirror", cwd=cwd)
            self.assertRefused(command, "merge", allow="push-mirror", cwd=cwd)
            self.assertAllowed(command, allow="push-mirror,merge", cwd=cwd)
        # ~ expands with the line's HOME (the test home here), not the guard process's.
        self.assertRefused(f"cd {elsewhere} && mux-service start x --cwd ~/r/work -- git push backup feat/x",
                           "push-mirror")
        self.assertAllowed(f"cd {elsewhere} && mux-service start x --cwd ~/r/work -- git push origin feat/x")
        # A line that changes HOME makes ~ ambiguous (bash 5.3 keeps expanding it with the HOME it started with,
        # sh, dash and zsh use the new one): unresolved.
        command = f"HOME={repos.base}; cd {elsewhere} && mux-service start x --cwd ~/work -- git push origin x"
        self.assertRefused(command, "push-mirror")
        self.assertAllowed(command, allow="push-mirror,merge")
        # An empty expansion before the subcommand is dropped by the shell (review finding 3).
        self.assertRefused("E=; mux-service start x --cwd . -- git $E push backup feat/x", "push-mirror", cwd=work)
        # Only a push needs them: other commands, a resolved directory and a local push are unchanged.
        for command, cwd in (("mkdir build && mux-service start web --cwd build -- python3 -m http.server --merge", None),
                             (f"cd {elsewhere}/new && git commit -m 'merge notes'", None),
                             ("herdr-service start web --machine box2 --cwd /srv -- npm run dev --merge-assets", None),
                             (f"cd {elsewhere} && cd {work} && git push origin feat/x", None),
                             (f"cd {elsewhere}/later; git -C {work} push origin feat/x", None),
                             ("cd $UNSET && git push . HEAD:other", work)):
            self.assertAllowed(command, cwd=cwd)
        chdir: list[str | None] = []
        self.assertEqual(lane_authority.unwrap(["herdr-service", "start", "x", "--machine", "box2", "--cwd", "/r", "--",
                                                "git", "push"], {}, chdir), ["git", "push"])
        self.assertEqual(chdir, [None])

    def test_glab_merge_past_flags_and_through_its_api(self) -> None:
        # Issue #56: glab finds its subcommand as cobra does, past a flag's separate value (`mr -R o/r merge`), and
        # `glab api` PUT on a merge request's merge endpoint merges too. The glab shim applies the same rule.
        for command in ("glab mr merge 1", "glab mr accept 1", "glab mr -R o/r merge 1", "glab mr --repo o/r merge",
                        "glab api -X PUT projects/1/merge_requests/2/merge",
                        "glab api --method=put projects/o%2Fr/merge_requests/2/merge?squash=true"):
            # `accept` (merge's alias) misses the hooks' keyword prefilter: the glab shim covers it at exec time.
            self.assertRefused(command, "merge", expect_prefilter="accept" not in command)
            self.assertAllowed(command, allow="merge")
        for command in ("glab mr create --title merge", "glab mr list --label merge",
                        "glab api projects/1/merge_requests/2/merge", "glab api -X PUT projects/1/issues/2 -f merge=1"):
            self.assertAllowed(command)

    def test_direnv_edit_and_direnv_bash(self) -> None:
        # Review of PR #41, finding 2: `direnv edit` runs `bash -c "$EDITOR PATH"` (direnv 2.38, even for a missing
        # file); DIRENV_BASH replaces that bash.
        repos = Repos(self.base / "r")
        for command, capability, cwd in (
                ("EDITOR='glab mr merge 1 #' direnv edit /home/example-user/x", "merge", None),
                ("EDITOR='forge-task finish 5 --head abc #' direnv edit /home/example-user/x", "forge-finish", None),
                ("EDITOR='/opt/homebrew/bin/gh pr merge 1 #' direnv edit /home/example-user/x", "merge", None),
                ("EDITOR='/opt/homebrew/bin/kubectl --context prod-1 get pods #' direnv edit /home/example-user/x",
                 "kube-production", None),
                ("EDITOR='env -u GIT_CONFIG_COUNT /usr/bin/git push origin HEAD:main #' direnv edit /home/example-user/x",
                 "merge", repos.work),
                ("EDITOR='glab mr merge 1 #'; direnv edit", "merge", None),
                ("DIRENV_BASH=/bin/bash EDITOR='gh pr merge 1 #' direnv edit /home/example-user/x", "merge", None)):
            self.assertRefused(command, capability, cwd=cwd)
            self.assertAllowed(command, allow=capability, cwd=cwd)
        self.assertRefused("direnv edit /home/example-user/x && echo merge", "merge", EDITOR="glab mr merge 1 #")
        for command in ("EDITOR=nvim direnv edit . && git push origin feat/x", "EDITOR= direnv edit && echo merge",
                        "EDITOR='code --wait' direnv edit /home/example-user/merge/.envrc"):
            self.assertAllowed(command)
        every = ",".join(lane_authority.CAPABILITIES)
        for command in ("DIRENV_BASH=python3 EDITOR='true' direnv edit /home/example-user/merge",
                        "DIRENV_BASH=fish direnv exec . git push origin feat/x",
                        "DIRENV_BASH=$UNSET direnv exec . git push origin feat/x"):
            self.assertRegex(self.reason(command, allow=every) or "", UNREADABLE, command)

    def test_direnv_exec_directory_named_after_a_program(self) -> None:
        # Review of PR #41, finding 6: an existing directory named literally, in a line that is this one command,
        # is only a directory (no FILE ARGS reading); anywhere else both readings stay.
        for name in ("helm", "kubectl", "fish", "zsh", "mux-service"):
            (self.base / name).mkdir()
        (self.base / "chart").mkdir()
        (self.home / ".kube").mkdir()
        (self.home / ".kube/config").write_text(self.kubeconfig("prod.yaml", "app-production").read_text())
        for command in ("direnv exec ./helm helm template x ./chart", "direnv exec ./helm git push origin feat/x",
                        "direnv exec ./kubectl kubectl config get-contexts", "direnv exec ./fish git push origin feat/x",
                        "direnv exec ./mux-service git push origin feat/x", "direnv exec ./zsh git commit -m \"don't merge\"",
                        "direnv exec ./helm/ helm template x ./chart", "timeout 9 direnv exec fish git push origin feat/x"):
            self.assertAllowed(command)
        self.assertRefused("direnv exec ./fish gh pr merge 1", "merge")
        self.assertAllowed("direnv exec ./fish gh pr merge 1", allow="merge")
        every = ",".join(lane_authority.CAPABILITIES)
        (self.base / "fishfile").write_text("")
        for command in ("true && direnv exec ./fish git push origin feat/x",  # an earlier command may replace it
                        "direnv exec ./fish git push origin feat/x; true",
                        "sh -c 'direnv exec ./fish git push origin feat/x'",
                        "direnv exec . direnv exec ./fish git push origin feat/x",  # after an .envrc ran
                        "D=./fish; direnv exec $D git push origin feat/x",
                        "cd $UNSET; direnv exec fish git push origin feat/x",
                        "direnv exec ./missing/fish git push origin feat/x"):
            self.assertRegex(self.reason(command, allow=every) or "", UNREADABLE, command)

    def test_second_review_directories_and_repositories(self) -> None:
        # Second review of PR #41: N2 (--machine scope, uv --directory, sudo -D, an empty program word), N3
        # (--git-dir, --work-tree, GIT_DIR, GIT_WORK_TREE) and N5 (direnv exec narrowing).
        repos = Repos(self.home / "r")  # a checkout on main, with origin and the mirror remotes backup and fork
        work = repos.work
        elsewhere = self.base / "elsewhere"
        elsewhere.mkdir()
        glob = str(work)[:-1] + "?"
        both = (  # the remote and the default branch are unknown: push-mirror and merge
            (f"herdr-service start x --machine box2 -- sh -c 'cd {work} && git push backup feat/x'", None),
            (f"herdr-service start x --machine box2 -- git -C {work} push backup feat/x", None),
            (f"herdr-service start x --machine box2 -- env -C {work} git push backup feat/x", None),
            (f"herdr-service start x --machine box2 --cwd {work} -- sh -c 'cd {elsewhere}; cd {work}; git push origin HEAD'",
             None),
            (f'D=$(pwd); cd {elsewhere} && mux-service start x --cwd . -- git --git-dir "$D/.git" push backup feat/x', work),
            (f"cd {elsewhere} && mux-service start x --cwd . -- git --git-dir {glob}/.git push backup feat/x", None),
            (f'D=$(pwd); cd {elsewhere} && mux-service start x --cwd . -- env GIT_DIR="$D/.git" git push backup feat/x',
             work),
            (f"ln -s {work}/.git {self.base}/g && cd {elsewhere} && mux-service start x --cwd . -- git --git-dir "
             f"{self.base}/g push backup feat/x", None),
            (f"cd {elsewhere} && git --work-tree {self.base}/missing --git-dir {work}/.git push backup feat/x", None),
            (f'export GIT_DIR="$(pwd)/.git"; cd {elsewhere} && git push backup feat/x', work),
            (f"cd {elsewhere} && GIT_DIR= git push backup feat/x", None))
        for command, cwd in both:
            self.assertRefused(command, "push-mirror", cwd=cwd)
            self.assertRefused(command, "merge", allow="push-mirror", cwd=cwd)
            self.assertAllowed(command, allow="push-mirror,merge", cwd=cwd)
        # At exec time an unresolved --work-tree still leaves the pre-push hook check to run.
        guard = lane_authority.Guard(str(work), repos.env, {"push-mirror", "merge"})
        with unittest.mock.patch.object(lane_authority.Guard, "hook_bypass",
                                        return_value=lane_authority.Refusal("push-force", "hook")) as bypass:
            refusal = guard.exec_git([f"--work-tree={self.base}/missing", "push", "origin", "feat/x"])
        bypass.assert_called_once()
        self.assertEqual(refusal.capability if refusal else None, "push-force")
        # uv --directory and sudo -D run the command in their directory; a dropped `$X` before cd still moves.
        for command in (f"cd {elsewhere} && uv --directory {work} run --no-project mux-service start x --cwd . -- "
                        "git push backup feat/x",
                        f"cd {elsewhere} && uv run --directory={work} mux-service start x --cwd . -- git push backup feat/x",
                        f"cd {elsewhere} && sudo -D {work} mux-service start x --cwd . -- git push backup feat/x",
                        f"cd {elsewhere} && X=''; $X cd {work} && mux-service start x --cwd . -- git push backup feat/x",
                        f"cd {elsewhere} && git --git-dir {work}/.git push backup feat/x",
                        f"cd {elsewhere} && GIT_DIR={work}/.git git push backup feat/x",
                        f"cd {elsewhere} && export GIT_DIR={work}/.git; git push backup feat/x"):
            self.assertRefused(command, "push-mirror")
            self.assertAllowed(command, allow="push-mirror")
        for command in (f"cd {elsewhere} && uv --directory {work} run --no-project git push origin feat/x",
                        f"cd {elsewhere} && git --git-dir {work}/.git push origin feat/x",
                        f"cd {elsewhere} && GIT_DIR={work}/.git GIT_WORK_TREE={work} git push origin feat/x"):
            self.assertAllowed(command)
        self.assertRefused(f"cd {elsewhere} && uv --directory {work} run git push origin HEAD:main", "merge")
        # An unset program word is refused; a value with spaces that bash splits and zsh keeps leaves the directory
        # unknown when the two readings end in different directories.
        every = ",".join(lane_authority.CAPABILITIES)
        self.assertRegex(self.reason(f"cd {elsewhere}; $UNSET cd {work}; git push origin feat/x", allow=every) or "",
                         UNREADABLE)
        spaced = Repos(self.base / "my repo")
        command = f'D="{spaced.work}"; cd $D && git push origin feat/x'
        self.assertRefused(command, "push-mirror", cwd=spaced.base)
        self.assertAllowed(command, allow="push-mirror,merge", cwd=spaced.base)
        self.assertAllowed(f'D="{spaced.work}"; cd "$D" && git push origin feat/x', cwd=spaced.base)
        # A line that unsets or sets the lane's git configuration variables skips its pre-push check.
        for command in ("unset GIT_CONFIG_COUNT; git push origin feat/x", "export GIT_CONFIG_COUNT=0; git push origin feat/x"):
            self.assertRefused(command, "push-mirror", cwd=work, GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0="hook.x.event",
                               GIT_CONFIG_VALUE_0="pre-push")
        # N5: direnv exec reads both FILE ARGS and DIR COMMAND behind a wrapper that changes directory or for a ~ path.
        bindir = self.base / "bin"
        bindir.mkdir()
        (bindir / "glab").write_text("#!/bin/sh\n")
        (self.base / "glab").mkdir()
        (self.home / "glab").mkdir()
        self.assertAllowed("direnv exec ./glab mr merge 1")  # an existing directory, the whole line: DIR COMMAND
        for command in (f"uv --directory {bindir} run --no-project direnv exec ./glab mr merge 1",
                        f"sudo -D {bindir} direnv exec ./glab mr merge 1", "direnv exec '~/glab' mr merge 1",
                        "direnv exec ~/glab mr merge 1", f"env -C {self.base} direnv exec ./glab mr merge 1"):
            self.assertRefused(command, "merge")
            self.assertAllowed(command, allow="merge")

    def test_service_help_and_safe_run_grammar(self) -> None:
        # Review of PR #41, finding 5: `start --help`/`-h` prints the help and exits (argparse) without a name or
        # --cwd; with a command after `--` the command is still checked.
        for command in ("mux-service start --help && git push origin feat/x", "mux-service start -h && git push origin feat/x",
                        "herdr-service start --help | grep merge", "mux-service run --help && echo merge",
                        "mux-service start --he -- && echo merge"):
            self.assertAllowed(command)
        self.assertRefused("mux-service start x --cwd . -h -- gh pr merge 1", "merge")
        # Finding 4: pi/bin/safe-run stops at its first other word, so the wrapped mux-service and direnv are read
        # with their own grammar (--cwd included).
        repos = Repos(self.base / "r")
        elsewhere = self.base / "elsewhere"
        elsewhere.mkdir()
        command = (f'cd {elsewhere} && safe-run --trust-home --network --rw "$HOME" mux-service start x '
                   f"--cwd {repos.work} -- git push backup feat/x")
        self.assertRefused(command, "push-mirror")
        self.assertAllowed(command, allow="push-mirror")
        self.assertEqual(lane_authority.unwrap(["safe-run", "--rw", "/r", "--", "gh", "pr", "merge", "--"], {}),
                         ["gh", "pr", "merge", "--"])
        self.assertEqual(lane_authority.unwrap(["safe-run", "--network", "nice", "-n", "1", "gh", "--", "x"], {}),
                         ["gh", "--", "x"])

    def test_merge(self) -> None:
        for command in ("gh pr merge 12 --merge", "cd /tmp && GH_TOKEN=x gh pr merge 3 -R a/b",
                        "true; gh pr merge", "env -i A=1 gh pr merge 1", "sudo -u me nice -n 5 gh pr merge 1",
                        "herdr-heavy --wait-min 3 -- gh pr merge 1", "timeout 30 gh pr merge 1",
                        "bash -lc 'gh pr merge 1'", "eval gh pr merge 1", "echo $(gh pr merge 1)",
                        "x=`gh pr merge 1`", "/opt/homebrew/bin/gh pr merge 1 2>&1 | tail -1",
                        "gh api -X PUT repos/o/r/pulls/5/merge", "glab mr merge 4",
                        "gh pr view 1 &&\n  gh pr merge 1", "echo ${x:-$(gh pr merge 1)}",
                        "echo ${x:-`gh pr merge 1`}", "echo $((gh pr merge 1); true)"):
            self.assertRefused(command, "merge")
        for command in ("gh pr view 1", "gh pr merge-queue-status", "echo gh-pr-merge", "echo 'gh pr merge'",
                        'git commit -m "gh pr merge 1"', "grep -r 'gh pr merge' docs", "# gh pr merge 1",
                        "gh api repos/o/r/pulls/5/merge", "command -v gh",
                        "git commit -F - <<'EOF'\ngh pr merge 1\nEOF\ngit log -1",
                        'git commit -m "$(cat <<EOF\ngh pr merge 1\nEOF\n)"'):
            self.assertAllowed(command)
        self.assertAllowed("gh pr merge 1", allow="merge")
        self.assertAllowed("gh pr merge 1", allow="forge-ready, merge")

    def test_shell_c_script_after_options(self) -> None:
        """The -c script is the first positional after the options, wherever -c stands among them."""
        for command in (*SHELL_OPTION_MERGE_FIXTURES, "bash -c -e 'gh pr merge 1'", "bash -co pipefail 'gh pr merge 1'",
                        "bash +o pipefail -c 'gh pr merge 1'", "bash -O extglob -c 'gh pr merge 1'",
                        "bash +c 'gh pr merge 1'", "bash --rcfile /dev/null -c 'gh pr merge 1'",
                        "sh -c -- 'gh pr merge 1'", "sh -c - 'gh pr merge 1'", "zsh -O -c 'gh pr merge 1'",
                        "zsh --emulate sh -c 'gh pr merge 1'", "zsh -o pipefail -c 'gh pr merge 1'",
                        "ksh -o pipefail -c 'gh pr merge 1'", "dash -e -c 'gh pr merge 1'"):
            self.assertRefused(command, "merge")
        for command in ("bash -o pipefail -c 'gh pr view 1'", "bash script.sh 'gh pr merge 1'",
                        "bash -- -c 'gh pr merge 1'", "bash - -c 'gh pr merge 1'", "bash -o pipefail",
                        "bash -c"):
            self.assertAllowed(command)
        self.assertAllowed("bash -euo pipefail -c 'gh pr merge 1'", allow="merge")

    def test_shell_option_grammars(self) -> None:
        """zsh/ksh words are all candidates; a word outside a bash/sh/dash grammar makes every later one."""
        for command in (*SHELL_GRAMMAR_MERGE_FIXTURES, *SHELL_WORD_MERGE_FIXTURES, *SHELL_WORD_FALSE_REFUSALS):
            self.assertRefused(command, "merge")
            self.assertAllowed(command, allow="merge")
        for command in (*SHELL_GRAMMAR_BG_FIXTURES, *SHELL_WORD_BG_FIXTURES):
            self.assertRegex(command, LANE_BG_PREFILTER, command)
            self.assertIn("cannot background commands with `&`", self.reason(command) or "", command)
        for command in SHELL_GRAMMAR_ALLOWED:
            self.assertRegex(command, LANE_PREFILTER, command)
            self.assertAllowed(command)
        def scripts(name: str, args: list[str]) -> list[str]:
            return list(lane_authority._shell_scripts(name, args))

        self.assertEqual(scripts("zsh", ["-c", "A"]), ["-c", "A", "-c A"])
        self.assertEqual(scripts("ksh", ["s.ksh", "a b", "c'd"]),
                         ["s.ksh", "a b", "c'd", "s.ksh 'a b' 'c'\"'\"'d'", "a b 'c'\"'\"'d'"])
        self.assertEqual(scripts("rksh", ["-e", "x"]), ["-e", "x", "-e x"])  # aliases are word shells too
        self.assertEqual(scripts("bash", ["-Q", "A", "B"]), ["-Q", "A", "B"])  # not understood: every later word
        self.assertEqual(scripts("dash", ["--norc", "-c", "A"]), ["--norc", "-c", "A"])
        self.assertEqual(scripts("bash", ["-oc", "pipefail", "A"]), ["A"])
        self.assertEqual(scripts("bash", ["script.sh", "A"]), [])
        # Candidates grow quadratically with a word shell's words and nest exponentially: past the budget the
        # command is refused (never allowed by a slow or timed-out check).
        for command in (" ".join(["zsh"] * 40), "zsh script.zsh " + " ".join(f"f{i}" for i in range(2500))):
            reason = self.reason(command) or ""
            self.assertIn("nests more shell command lines than the guard checks", reason, command[:40])
            self.assertIsNotNone(self.reason(command, allow="merge, push-mirror"), command[:40])
        # Every fixture is checked in-process (prefilter regex + coordinator behavior); a representative
        # dozen then verify the real sh hooks (claude, codex, agy) and Pi adapter subprocess wiring.
        outside_env = clean_env(HOME=str(self.home))
        from harness_config import LANE_GUARD, lane_guard_command
        installed = self.home / LANE_GUARD
        install_guard(installed)
        spy_dir, spy_log = self._python_spy()
        path = f"{spy_dir}:{os.environ.get('PATH', '')}"
        lane_env = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="", PATH=path)
        outside_spy_env = clean_env(HOME=str(self.home), PATH=path)
        refused = (*SHELL_GRAMMAR_MERGE_FIXTURES, *SHELL_GRAMMAR_BG_FIXTURES, *SHELL_OPTION_MERGE_FIXTURES,
                   *SHELL_WORD_MERGE_FIXTURES, *SHELL_WORD_BG_FIXTURES,
                   "bash -o pipefail -c 'sleep 1 &'", "bash -euo pipefail -c 'sleep 1 &'",
                   "bash --noprofile -c 'sleep 1 &'")
        backgrounds = (*SHELL_GRAMMAR_BG_FIXTURES, *SHELL_WORD_BG_FIXTURES, *refused[-3:])
        for command in refused:
            background = command in backgrounds
            self.assertRegex(command, LANE_BG_PREFILTER if background else LANE_PREFILTER, command)
            coordinator = lane_authority.refusal_reason(command, str(self.base), outside_env)
            if background:
                self.assertIn("Root sessions do not background commands with `&`", coordinator or "", command)
            else:
                self.assertIsNone(coordinator, command)
        hook_sample = (
            SHELL_OPTION_MERGE_FIXTURES[0],
            "zsh -opipefail -c 'gh pr merge 1'",
            "zsh +-glob -c 'gh pr merge 1'",
            "ksh -o -c 'gh pr merge 1'",
            "ksh 'true;' sh -c 'gh pr merge 1'",
            "zsh --emulate sh -eb -c 'gh pr merge 1'",
            "exec -a sh zsh -eb -c 'gh pr merge 1'",
            "bash -euo pipefail -c 'sleep 1 &'",
            "bash --noprofile -c 'sleep 1 &'",
            SHELL_GRAMMAR_BG_FIXTURES[0],
            SHELL_WORD_BG_FIXTURES[0],
        )
        for command in hook_sample:
            background = command in backgrounds
            for harness in ("claude", "codex", "agy"):
                hook_cmd = lane_guard_command(self.home, harness)
                payload = self._hook_payload(harness, command, self.base)
                spy_log.unlink(missing_ok=True)
                result = subprocess.run(["sh", "-c", hook_cmd], input=payload, capture_output=True, text=True,
                                        env=lane_env)
                self.assertEqual(result.returncode, 0, (harness, command, result.stderr))
                self.assertTrue(spy_log.exists(), f"{harness} prefilter missed: {command!r}")
                body = json.loads(result.stdout)
                decision = body["decision"] if harness == "agy" else body["hookSpecificOutput"]["permissionDecision"]
                self.assertEqual(decision, "deny", (harness, command))
                spy_log.unlink(missing_ok=True)
                outside = subprocess.run(["sh", "-c", hook_cmd], input=payload, capture_output=True, text=True,
                                         env=outside_spy_env)
                self.assertEqual(outside.returncode, 0, (harness, command, outside.stderr))
                self.assertEqual(spy_log.exists(), background, f"{harness} outside a lane: {command!r}")
                if background:
                    body = json.loads(outside.stdout)
                    decision = body["decision"] if harness == "agy" else body["hookSpecificOutput"]["permissionDecision"]
                    self.assertEqual(decision, "deny", (harness, command))
                elif harness == "agy":
                    self.assertEqual(json.loads(outside.stdout), {"decision": "ask"}, command)
                else:
                    self.assertEqual(outside.stdout, "", (harness, command))
            reply = json.loads(self.run_adapter("pi", {"command": command, "cwd": str(self.base)},
                                                LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="").stdout)
            self.assertTrue(reply["block"], command)
            reply = json.loads(self.run_adapter("pi", {"command": command, "cwd": str(self.base)}).stdout)
            self.assertEqual(reply["block"], background, command)

    def test_fail_closed(self) -> None:
        """What the guard cannot read with certainty is refused, never allowed."""
        nested = "gh pr merge 1"
        for _ in range(9):
            nested = f"bash -c {shlex.quote(nested)}"
        for command in FAIL_CLOSED_MERGE_FIXTURES:
            self.assertRegex(command, LANE_PREFILTER, command)
            self.assertRefused(command, "merge")
            self.assertAllowed(command, allow="merge")
        every = ",".join(lane_authority.CAPABILITIES)
        for command in (*FAIL_CLOSED_UNREADABLE_FIXTURES, nested):
            self.assertRegex(command, LANE_PREFILTER, command)
            self.assertRegex(self.reason(command, allow=every) or "", UNREADABLE, command)
        for command in FAIL_CLOSED_ALLOWED:
            self.assertRegex(command, LANE_PREFILTER, command)
            self.assertAllowed(command)
        # A program path or PATH entry that resolves to a shell is that shell.
        link = self.base / "mysh"
        link.symlink_to(shutil.which("sh") or "/bin/sh")
        self.assertRefused("./mysh -c 'gh pr merge 1'", "merge")
        self.assertRefused("mysh -c 'gh pr merge 1'", "merge", PATH=f"{self.base}:{os.environ.get('PATH', '')}")
        kinds = {name: lane_authority.shell_kind(name) for name in (
            "sh", "bash", "rbash", "bash5", "bash-5.3", "dash", "zsh", "zsh-5.9.2", "zsh-static", "rzsh", "ksh93",
            "ksh2020", "mksh", "oksh", "pdksh", "ash", "tcsh", "fish", "shfmt", "shellcheck", "dashboard", "gh")}
        self.assertEqual(kinds, {"sh": "sh", "bash": "bash", "rbash": "bash", "bash5": "bash", "bash-5.3": "bash",
                                 "dash": "dash", "zsh": "word", "zsh-5.9.2": "word", "zsh-static": "word",
                                 "rzsh": "word", "ksh93": "word", "ksh2020": "word", "mksh": "word", "oksh": "word",
                                 "pdksh": "word", "ash": "word", "tcsh": "other", "fish": "other", "shfmt": None,
                                 "shellcheck": None, "dashboard": None, "gh": None})
        # Lexer and wrappers: unbalanced text and unknown options raise; heredoc bodies inside $(...) do not.
        for text in ('echo "', "echo 'a", "echo `a", "echo $(a", "echo ${a", "echo $'a", 'echo "$(a"'):
            with self.assertRaises(lane_authority.Uncheckable, msg=text):
                lane_authority._lex(text)
        self.assertEqual(lane_authority.lex("echo \"$(cat <<'EOF'\nit's\nEOF\n)\"; next"),
                         [["cat"], ["echo", "$(cat <<'EOF'\nit's\nEOF\n)"], ["next"]])
        with self.assertRaises(lane_authority.Uncheckable):
            list(lane_authority._shell_scripts("ksh", ['eval "', "gh pr", "merge 1"]))
        self.assertEqual(lane_authority.unwrap(["env", "-S", "bash -c x", "y"], {}), ["bash", "-c", "x", "y"])
        self.assertEqual(lane_authority.unwrap(["nocorrect", "X=1", "sh"], {}), ["sh"])
        self.assertIsNone(lane_authority.unwrap(["command", "-pv", "bash"], {}))
        for words in (["nice", "--adj", "5", "x"], ["sudo", "-Z", "x"], ["timeout", "--kill", "1", "2", "x"]):
            with self.assertRaises(lane_authority.Uncheckable, msg=words):
                lane_authority.unwrap(words, {})
        # Prefix assignments reach a child shell (HELM_KUBECONTEXT, a remote name).
        for command in ("HELM_KUBECONTEXT=prod-1 bash -c 'helm list'", "HELM_KUBECONTEXT=prod-1 zsh -c 'helm list'",
                        "env HELM_KUBECONTEXT=prod-1 zsh -c 'helm list'"):
            self.assertRefused(command, "kube-production")
        # An error while reading a lane command refuses it; outside a lane nothing is checked.
        with unittest.mock.patch.object(lane_authority.Guard, "check", side_effect=RuntimeError("boom")):
            self.assertRegex(self.reason("git push origin feat/x") or "", "cannot read it with certainty")
            self.assertIsNone(lane_authority.refusal_reason("git push origin feat/x", str(self.base),
                                                            clean_env(HOME=str(self.home))))
        outside = clean_env(HOME=str(self.home))
        for command in (*FAIL_CLOSED_MERGE_FIXTURES, *FAIL_CLOSED_UNREADABLE_FIXTURES, nested):
            self.assertIsNone(lane_authority.refusal_reason(command, str(self.base), outside), command)
        # Through the real sh hooks and Pi adapter: every fixture was checked in-process above (Guard.check +
        # prefilter); run a representative dozen (merge + unreadable across shells, wrappers, compound commands,
        # mux-service, direnv, safe-run, budgets and dynamic words) end-to-end through each harness hook.
        from harness_config import LANE_GUARD, lane_guard_command
        installed = self.home / LANE_GUARD
        install_guard(installed)
        spy_dir, spy_log = self._python_spy()
        # The unreadable ones with every capability granted, so each reaches what it cannot read (the nested direnv
        # exec its check budget) instead of stopping at its first gated leaf.
        merge_sample = (
            "zsh-5.9.2 -c 'gh pr merge 1'",
            "env -S 'zsh -c \"gh pr merge 1\"'",
            "case x in a) glab mr merge 1;; esac",
            "mux-service start x --cwd . -- gh pr merge 1",
            "EDITOR='glab mr merge 1 #' direnv edit /home/example-user/x",
            "safe-run --trust-home --network direnv exec . gh pr merge 1 --",
        )
        unreadable_sample = (
            "ksh 'eval \"' 'gh pr' 'merge 1'",
            "eval eval eval eval eval eval eval eval eval gh pr merge 1",
            "fish -c 'gh pr merge 1'",
            "mux-service start x --cwd . --bogus -- gh pr merge 1",
            "direnv exec " * 20 + "gh pr merge 1",
            "$UNSET glab mr merge 1",
        )
        cases = [(command, "", None) for command in merge_sample]
        cases += [(command, every, UNREADABLE) for command in unreadable_sample]
        for command, allow, expected in cases:
            lane_env = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW=allow,
                                 PATH=f"{spy_dir}:{os.environ.get('PATH', '')}")
            for harness in ("claude", "codex", "agy"):
                spy_log.unlink(missing_ok=True)
                result = subprocess.run(["sh", "-c", lane_guard_command(self.home, harness)], capture_output=True,
                                        input=self._hook_payload(harness, command, self.base), text=True, env=lane_env)
                self.assertEqual(result.returncode, 0, (harness, command, result.stderr))
                self.assertTrue(spy_log.exists(), f"{harness} prefilter missed: {command!r}")
                body = json.loads(result.stdout)
                if harness == "agy":
                    decision, reason = body["decision"], body.get("reason", "")
                else:
                    output = body["hookSpecificOutput"]
                    decision, reason = output["permissionDecision"], output.get("permissionDecisionReason", "")
                self.assertEqual(decision, "deny", (harness, command))
                if expected:
                    self.assertRegex(reason, expected, (harness, command))
            reply = json.loads(self.run_adapter("pi", {"command": command, "cwd": str(self.base)},
                                                LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW=allow).stdout)
            self.assertTrue(reply["block"], command)
            if expected:
                self.assertRegex(reply["reason"], expected, ("pi", command))

    def test_shell_families_match_only_shells(self) -> None:
        """A shell name takes only a version or packaging suffix; named tools are not shells."""
        shells = ("bash", "bash5", "bash-5.3", "bash5.2", "rbash", "bash.exe", "zsh", "zsh5", "zsh-5.9.2",
                  "zsh-static", "rzsh", "ksh", "ksh93", "ksh93u+", "ksh2020", "rksh", "mksh", "lksh", "oksh", "pdksh",
                  "ash", "yash", "posh", "hush", "osh", "ysh", "dash", "sh", "sh.distrib", "csh", "tcsh", "fish",
                  "pwsh", "pwsh7", "pwsh-preview", "powershell", "nu", "elvish", "xonsh", "rc", "es")
        self.assertEqual([name for name in shells if lane_authority.shell_kind(name) is None], [])
        tools = ("bashunit", "bashbug", "bash_helper.py", "bash5_helper.py", "zsh_helper.py",
                 "zsh-autosuggestions.plugin.zsh", "kshfmt", "es-check", "esbuild", "rc-service", "rc_check.py",
                 "rclone", "fish_indent", "fishery", "nushell", "dashboard", "shfmt", "shellcheck", "sha256sum",
                 "sh_merge.js", "dash.ts", "ash.py")
        self.assertEqual({name: kind for name in tools if (kind := lane_authority.shell_kind(name))}, {})
        for command in EVERYDAY_ALLOWED:
            self.assertRegex(command, LANE_PREFILTER, command)
            self.assertAllowed(command)
        # The shells themselves are still read, versioned or not.
        for command in ("bash-5.3 -c 'gh pr merge 1'", "zsh-5.9.2 -c 'gh pr merge 1'", "pwsh7 -c 'gh pr merge 1'",
                        "sh.distrib -c 'gh pr merge 1'"):
            self.assertIsNotNone(self.reason(command), command)

    def test_forge_task(self) -> None:
        tool ="skills/forge-pr-workflow/scripts/forge_task.py"
        self.assertRefused(f"python3 {tool} ready 5", "forge-ready")
        self.assertRefused(f"python3 -u {tool} -R o/r finish 5 --head abc", "forge-finish")
        self.assertRefused(f"FT={tool}; python3 $FT finish 5 --head abc", "forge-finish")
        self.assertRefused(f"FT={tool} && python3 \"${{FT}}\" ready 5", "forge-ready")
        self.assertRefused("forge-task finish 5 --head abc", "forge-finish")
        self.assertRefused(f"uv run --python 3.13 python {tool} ready 5", "forge-ready")
        self.assertRefused(f"python3 {tool} ready 5", "forge-ready", allow="forge-finish")
        for command in (f"python3 {tool} start --issue 3", f"python3 {tool} open --issue 3 --title t --body-file b",
                        f"python3 {tool} status 3 start", f"python3 {tool} --help", "python3 other.py ready 5"):
            self.assertAllowed(command)
        self.assertAllowed(f"python3 {tool} ready 5", allow="forge-ready")
        self.assertAllowed(f"python3 {tool} finish 5 --head a", allow="forge-finish")

    def test_forge_task_subcommand_help_allowed_without_capability(self) -> None:
        """Issue #27: help on forge-task ready/finish prints usage and runs nothing, so a lane without the
        capability may run it (with or without leading options, via forge_task.py or the forge-task launcher)."""
        tool = "skills/forge-pr-workflow/scripts/forge_task.py"
        help_commands = (
            f"python3 {tool} ready --help",
            f"python3 {tool} ready -h",
            f"python3 {tool} finish --help",
            f"python3 {tool} finish -h",
            f"python3 {tool} -R owner/repo ready --help",
            f"python3 {tool} -R owner/repo ready -h",
            f"python3 {tool} -R owner/repo finish --help",
            f"python3 {tool} -R owner/repo finish -h",
            f"python3 {tool} -Rowner/repo finish --help",
            f"python3 {tool} --repo owner/repo finish --help",
            f"python3 {tool} --repo=owner/repo ready -h",
            f"python3 -u {tool} -R owner/repo finish --help",
            f"uv run --python 3.13 python {tool} ready --help",
            f'FT={tool}; python3 "$FT" finish -h',
            "forge-task ready --help",
            "forge-task ready -h",
            "forge-task finish --help",
            "forge-task finish -h",
            "forge-task -R owner/repo ready --help",
            "forge-task -R owner/repo ready -h",
            "forge-task -R owner/repo finish --help",
            "forge-task -R owner/repo finish -h",
            "forge-task -Rowner/repo finish --help",
            "forge-task --repo owner/repo finish --help",
            "forge-task --repo=owner/repo ready -h",
            "/usr/local/bin/forge-task finish --help",
            f"python3 {tool} finish --help && echo ok",
        )
        for command in help_commands:
            with self.subTest(command=command):
                self.assertAllowed(command)
        # Holding only the other capability also allows subcommand help.
        for command, allow in (
            (f"python3 {tool} ready --help", "forge-finish"),
            ("forge-task finish -h", "forge-ready"),
        ):
            with self.subTest(command=command, allow=allow):
                self.assertAllowed(command, allow=allow)
        # Allowing help on one subcommand still reaches and refuses a later gated subcommand in the same line.
        for command, capability in (
            (f"python3 {tool} ready --help; forge-task finish 26 --head deadbeef", "forge-finish"),
            ("forge-task finish --help && forge-task ready 26", "forge-ready"),
        ):
            with self.subTest(command=command):
                self.assertRefused(command, capability)

    def test_forge_task_subcommand_help_through_hook_adapters(self) -> None:
        """Every harness adapter lets forge-task ready/finish help through inside a lane without the capability."""
        tool = "skills/forge-pr-workflow/scripts/forge_task.py"
        lane = {"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": ""}
        for command in (f"python3 {tool} ready --help", "forge-task finish -h"):
            for harness in ("claude", "codex"):
                with self.subTest(harness=harness, command=command):
                    payload = {"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": str(self.base),
                               "tool_input": {"command": command}}
                    result = self.run_adapter(harness, payload, **lane)
                    self.assertEqual((result.returncode, result.stdout), (0, ""), (harness, command, result.stderr))
            with self.subTest(harness="agy", command=command):
                agy = {"toolCall": {"name": "run_command", "args": {"CommandLine": command, "Cwd": str(self.base)}},
                       "workspacePaths": [str(self.base)]}
                agy_result = self.run_adapter("agy", agy, **lane)
                self.assertEqual(agy_result.returncode, 0, (command, agy_result.stderr))
                self.assertEqual(json.loads(agy_result.stdout), {"decision": "ask"}, command)
            with self.subTest(harness="pi", command=command):
                pi_result = self.run_adapter("pi", {"command": command, "cwd": str(self.base)}, **lane)
                self.assertEqual(pi_result.returncode, 0, (command, pi_result.stderr))
                self.assertEqual(json.loads(pi_result.stdout), {"block": False, "reason": ""}, command)

    def test_forge_task_non_help_and_post_separator_help_still_refused(self) -> None:
        """Issue #27: non-help invocations, --help/-h only after `--`, option-value -h/--help, and chained
        gated commands remain refused without the capability."""
        tool = "skills/forge-pr-workflow/scripts/forge_task.py"
        refused = (
            (f"python3 {tool} ready 26", "forge-ready"),
            ("forge-task ready 26", "forge-ready"),
            (f"python3 {tool} -R owner/repo ready 26", "forge-ready"),
            ("forge-task -R owner/repo ready 26", "forge-ready"),
            (f"python3 {tool} finish 26 --head deadbeef", "forge-finish"),
            ("forge-task finish 26 --head deadbeef", "forge-finish"),
            (f"python3 {tool} finish 26 --head deadbeef --config-from-head", "forge-finish"),
            ("forge-task finish 26 --head deadbeef --config-from-head", "forge-finish"),
            (f"python3 {tool} -R owner/repo finish 26 --head deadbeef --config-from-head", "forge-finish"),
            ("forge-task -R owner/repo finish 26 --head deadbeef --config-from-head", "forge-finish"),
            # Help flag only after `--` separator does not count as help.
            (f"python3 {tool} finish 26 -- --help", "forge-finish"),
            (f"python3 {tool} finish 26 -- -h", "forge-finish"),
            ("forge-task finish 26 -- --help", "forge-finish"),
            ("forge-task finish 26 -- -h", "forge-finish"),
            (f"python3 {tool} ready 26 -- --help", "forge-ready"),
            (f"python3 {tool} ready 26 -- -h", "forge-ready"),
            ("forge-task ready 26 -- --help", "forge-ready"),
            ("forge-task ready 26 -- -h", "forge-ready"),
            (f"python3 {tool} -R owner/repo finish 26 --head deadbeef -- --help", "forge-finish"),
            ("forge-task -R owner/repo finish 26 --head deadbeef -- --help", "forge-finish"),
            # Leading option values that happen to be -h / --help are not subcommand help.
            ("forge-task -R -h finish 26 --head deadbeef", "forge-finish"),
            ("forge-task --repo --help ready 26", "forge-ready"),
            # An allowed help invocation does not mask a later gated command in the same line.
            ("forge-task ready --help && forge-task ready 26", "forge-ready"),
            (f"python3 {tool} finish --help && python3 {tool} finish 26 --head deadbeef", "forge-finish"),
        )
        for command, capability in refused:
            with self.subTest(command=command):
                self.assertRefused(command, capability)
        # Cross-capability isolation stays intact.
        self.assertRefused(f"python3 {tool} finish 26 --head deadbeef", "forge-finish", allow="forge-ready")
        self.assertRefused("forge-task finish 26 -- --help", "forge-finish", allow="forge-ready")
        self.assertRefused(f"python3 {tool} ready 26", "forge-ready", allow="forge-finish")
        self.assertRefused("forge-task ready 26 -- --help", "forge-ready", allow="forge-finish")

    def test_forge_task_with_capability_unaffected(self) -> None:
        """A lane granted forge-ready or forge-finish keeps running both real commands and help."""
        tool = "skills/forge-pr-workflow/scripts/forge_task.py"
        for command in (
            f"python3 {tool} ready 26",
            "forge-task ready 26",
            f"python3 {tool} -R owner/repo ready 26",
            f"python3 {tool} ready --help",
            "forge-task ready -h",
            "forge-task ready 26 -- --help",
        ):
            with self.subTest(allow="forge-ready", command=command):
                self.assertAllowed(command, allow="forge-ready")
        for command in (
            f"python3 {tool} finish 26 --head deadbeef",
            "forge-task finish 26 --head deadbeef --config-from-head",
            f"python3 {tool} -R owner/repo finish 26 --head deadbeef",
            f"python3 {tool} finish --help",
            "forge-task finish -h",
            "forge-task finish 26 -- --help",
        ):
            with self.subTest(allow="forge-finish", command=command):
                self.assertAllowed(command, allow="forge-finish")
        self.assertAllowed("forge-task ready 26 && forge-task finish 26 --head deadbeef",
                           allow="forge-ready,forge-finish")

    def test_git_push_to_a_non_owning_remote(self) -> None:
        repos = Repos(self.base / "r")
        work = repos.work
        repos.git("switch", "-q", "-c", "feat/x")
        for command in ("git push backup main", "git push fork HEAD", "git -C . push --repo=backup",
                        f"git push {repos.bare['backup']} main", "git push --force-with-lease backup main",
                        "git -c push.default=current push -o ci.skip backup", "git push -- backup main"):
            self.assertRefused(command, "push-mirror", cwd=work)
        for command in ("git push origin feat/x", "git push", "git push -u origin feat/x",
                        f"git push {repos.bare['origin']} feat/x", "git push . HEAD:other", "git push nosuch main",
                        "git pull backup main", "git fetch backup", "git log --grep push"):
            self.assertAllowed(command, cwd=work)
        self.assertAllowed("git push backup main", allow="push-mirror", cwd=work)
        # The default push remote counts: an upstream on another remote is refused.
        repos.git("config", "branch.feat/x.remote", "backup")
        self.assertRefused("git push", "push-mirror", cwd=work)
        repos.git("config", "branch.feat/x.pushRemote", "origin")
        self.assertAllowed("git push", cwd=work)
        # cd and -C move the check to that checkout.
        self.assertRefused(f"cd {work} && git push backup main", "push-mirror")
        self.assertRefused(f"git -C {work} push fork", "push-mirror")
        # So do the wrappers that run the command elsewhere: mux-job run --cwd, mux-service start --cwd and env -C.
        for command in (f"mux-job run push --cwd {work} -- git push backup main",
                        f"mux-job run push --keep-open --cwd={work} -- sh -c 'git push fork HEAD'",
                        f"mux-service start push --cwd {work} -- git push backup main",
                        f"herdr-service start push --ready up --cwd={work} -- sh -c 'git push fork HEAD'",
                        f"env -C {work} git push backup main"):
            self.assertRefused(command, "push-mirror")
        self.assertAllowed(f"mux-job run push --cwd {work} -- git push origin feat/x")
        self.assertAllowed(f"mux-service start push --cwd {work} -- git push origin feat/x")
        # A child shell's cd or assignment stays in the child: the later push is checked here.
        for command in ("bash -c 'cd /' && git push backup main", "sh -o pipefail -c 'cd /' && git push backup main",
                        "ksh -o pipefail 'cd /' && git push backup main", "zsh -c 'cd /'; git push backup main",
                        "R=backup; bash -c 'R=origin' && git push $R feat/x", "bash -c 'cd /'; git push fork HEAD",
                        # A prefix assignment reaches the child shell.
                        "R=backup bash -c 'git push $R feat/x'", "env R=backup zsh -c 'git push $R feat/x'"):
            self.assertRefused(command, "push-mirror", cwd=work)
        chdir: list[str] = []
        self.assertEqual(lane_authority.unwrap(["mux-job", "run", "p", "--cwd", "/r", "--", "git", "push"], {}, chdir),
                         ["git", "push"])
        self.assertEqual(chdir, ["/r"])

    def test_git_owning_remote_from_forge_toml_else_origin(self) -> None:
        repos = Repos(self.base / "r", forge='repo = "o/r"\nremote = "fork"\n')
        self.assertAllowed("git push fork other", cwd=repos.work)
        self.assertRefused("git push origin other", "push-mirror", cwd=repos.work)
        bare = Repos(self.base / "s", forge=None)
        self.assertAllowed("git push origin other", cwd=bare.work)
        self.assertRefused("git push backup other", "push-mirror", cwd=bare.work)

    def test_git_push_to_the_owning_default_branch_needs_merge(self) -> None:
        repos = Repos(self.base / "r")
        work = repos.work
        repos.git("switch", "-q", "-c", "feat/x")
        origin_url = repos.bare["origin"]
        for command in ("git push origin HEAD:main", "git push origin main", "git push origin +main",
                        "git push origin refs/heads/main", "git push -f origin feat/x:refs/heads/main",
                        "git push origin +HEAD:refs/heads/main", "git push origin :main",
                        "git push --delete origin main", "git push origin feat/x main", "git push --all origin",
                        "git push --mirror origin", f"git push {origin_url} HEAD:main", "git push -- origin main"):
            self.assertRefused(command, "merge", cwd=work)
        for command in ("git push origin feat/x", "git push origin HEAD", "git push -u origin HEAD:feat/y",
                        "git push origin main-fix", "git push origin refs/tags/v1", "git push --tags origin",
                        "git push origin v1:refs/tags/main", "git push", "git push origin"):
            self.assertAllowed(command, cwd=work)
        self.assertAllowed("git push origin HEAD:main", allow="merge", cwd=work)
        # A plain push whose upstream is the default branch.
        repos.git("config", "branch.feat/x.remote", "origin")
        repos.git("config", "branch.feat/x.merge", "refs/heads/main")
        for command in ("git push", "git push origin"):
            self.assertRefused(command, "merge", cwd=work)
        repos.git("config", "branch.feat/x.merge", "refs/heads/feat/x")
        self.assertAllowed("git push", cwd=work)
        # On the default branch itself, HEAD and a plain push are the default branch.
        repos.git("switch", "-q", "main")
        for command in ("git push", "git push origin", "git push origin HEAD"):
            self.assertRefused(command, "merge", cwd=work)

    def test_force_push_deletion_and_hook_skipping_on_the_command_line(self) -> None:
        """Push-force, and a push that would skip the lane's pre-push check, in the text guard too (the
        exec-time shim and hook apply the same rules)."""
        repos = Repos(self.base / "r")
        work = repos.work
        repos.git("switch", "-q", "-c", "feat/x")
        for command in ("git push --force origin feat/x", "git push -f origin feat/x", "git push -uf origin feat/x",
                        "git push --force-with-lease origin feat/x", "git push --force-with-lease=feat/x:abc origin feat/x",
                        "git push --force-if-includes origin feat/x", "git push origin +feat/x",
                        "git push origin +HEAD:feat/x", "git push origin :feat/x", "git push --delete origin feat/x",
                        "git push -d origin feat/x", "git push --prune origin 'refs/heads/*:refs/heads/*'",
                        "git push -o ci.skip -f origin feat/x", "sh -c 'git push -f origin feat/x'"):
            self.assertRefused(command, "push-force", cwd=work)
        for command in ("git push origin feat/x", "git push -u origin feat/x", "git push -o ci.skip origin feat/x",
                        "git push --no-force-with-lease origin feat/x", "git push origin feat/x:feat/y",
                        "git push --dry-run origin feat/x", "git push . +HEAD:other"):
            self.assertAllowed(command, cwd=work)
        self.assertAllowed("git push --force-with-lease origin feat/x", allow="push-force", cwd=work)
        # The capability the rule names comes first: another remote or the default branch, then the force.
        self.assertRefused("git push -f backup feat/x", "push-mirror", cwd=work)
        self.assertRefused("git push -f backup feat/x", "push-force", allow="push-mirror", cwd=work)
        self.assertRefused("git push -f origin HEAD:main", "push-force", allow="merge", cwd=work)
        # Skipping the lane's pre-push check needs every push capability.
        for command in ("git push --no-verify origin feat/x", "git -c hook.pre-push.enabled=false push origin feat/x",
                        "git --config-env=hook.dotfiles-lane-guard.command=X push origin feat/x",
                        "git send-pack ../origin.git feat/x"):
            self.assertRefused(command, "push-mirror", cwd=work)  # send-pack hits the prefilter too
            self.assertRefused(command, "push-force", allow="push-mirror,merge", cwd=work)
            self.assertAllowed(command, allow="push-mirror,merge,push-force", cwd=work)
        self.assertAllowed("git push --no-verify --verify origin feat/x", cwd=work)

    def test_text_guard_shared_bypass_regressions(self) -> None:
        """The bypasses the text guard shares with the exec-time check (test_lane_exec_guard.py's findings 1-5, 7,
        8), refused on the command line too."""
        repos = Repos(self.base / "r")
        work = repos.work
        repos.git("switch", "-q", "-c", "feat/x")
        backup, origin = repos.bare["backup"], repos.bare["origin"]
        # 1: abbreviated long options and a positional repository after --repo.
        for command, capability in (("git push --no-veri origin feat/x", "push-mirror"),
                                    ("git push --del origin feat/x", "push-force"),
                                    ("git push --force-w origin feat/x", "push-force"),
                                    ("git push --mir origin", "merge"), ("git push --pru origin", "push-force"),
                                    ("git push --al origin", "merge"), ("git push --bran origin", "merge"),
                                    ("git push --repo=origin backup feat/x", "push-mirror"),
                                    ("git push --rep origin backup feat/x", "push-mirror"),
                                    ("git push --no-v origin feat/x", "push-mirror")):
            with self.subTest(command=command):
                self.assertRefused(command, capability, cwd=work)
        for command in ("git push --dry origin feat/x", "git push --set-up origin feat/x",
                        "git push --no-force origin feat/x", "git push --recurse-submodules check origin feat/x",
                        "git push --repo=backup origin feat/x", "git push --no-verify --verify origin feat/x"):
            with self.subTest(command=command):
                self.assertAllowed(command, cwd=work)
        self.assertIn("cannot read", self.reason("git push --no-such-option origin feat/x", cwd=work) or "")
        # 2 and 3: configuration that can replace the lane's hook or redirect the push.
        for command, capability in ((f"git -c include.path={self.base}/evil.cfg push origin feat/x", "push-mirror"),
                                    ("git -c includeIf.onbranch:feat.path=x push origin feat/x", "push-mirror"),
                                    ("GIT_CONFIG_PARAMETERS=x git push origin feat/x", "push-mirror"),
                                    ("env GIT_CONFIG_COUNT=0 git push origin feat/x", "push-mirror"),
                                    (f"git -c remote.origin.pushurl={backup} push origin feat/x", "push-mirror"),
                                    (f"git -c remote.origin.url={backup} push origin feat/x", "push-mirror"),
                                    (f"git -c url.{backup}.pushInsteadOf={origin} push origin feat/x", "push-mirror"),
                                    (f"git -c url.{backup}.insteadof={origin} push origin feat/x", "push-mirror")):
            with self.subTest(command=command):
                self.assertRefused(command, capability, cwd=work)
        self.assertAllowed(f"git -c remote.origin.pushurl={backup} push origin feat/x", allow="push-mirror", cwd=work)
        # 4: gh api flags and query strings.
        for command in ("gh api -X=PUT repos/o/r/pulls/1/merge", "gh api -iX PUT repos/o/r/pulls/1/merge",
                        "gh api -iXPUT repos/o/r/pulls/1/merge", "gh api -p corsair -X PUT repos/o/r/pulls/1/merge",
                        "gh api --preview corsair -X PUT repos/o/r/pulls/1/merge",
                        "gh api -X PUT 'repos/o/r/pulls/1/merge?x=1'", "gh api --method=PUT /repos/o/r/pulls/1/merge/"):
            with self.subTest(command=command):
                self.assertRefused(command, "merge")
        for command in ("gh api repos/o/r/pulls/1/merge", "gh api -X GET 'repos/o/r/pulls/1/merge?x=1'"):
            self.assertAllowed(command)
        # 5: kubectl and helm: -h after `--` or as a flag's value, and global flags the guard does not list.
        prod = self.base / "prod.yaml"
        prod.write_text("contexts:\n- context:\n    cluster: k8s-prod\n  name: app-production\n"
                        "current-context: app-production\n")
        for command in ("kubectl exec pod1 -- ls -h", "helm upgrade app ./chart --description -h",
                        "kubectl --username help delete pod x", "kubectl --tls-server-name config delete pod x",
                        "helm --kube-as-group repo uninstall app", "helm --kube-tls-server-name version uninstall app"):
            with self.subTest(command=command):
                self.assertRefused(command, "kube-production", KUBECONFIG=str(prod))
        for command in ("kubectl get pods -h", "kubectl --help", "kubectl --username=u config view"):
            self.assertAllowed(command, KUBECONFIG=str(prod))
        # 7: `eval --` runs its arguments in bash and zsh.
        self.assertRefused("eval -- 'gh pr merge 1'", "merge")
        self.assertRefused("builtin eval -- 'gh pr merge 1'", "merge")
        # 8: --git-dir and --work-tree: the repository's own forge.toml, never the one in the current directory.
        fake = self.base / "fake"
        (fake / ".agents").mkdir(parents=True)
        (fake / ".agents/forge.toml").write_text('remote = "backup"\ndefault_branch = "nonexistent"\n')
        for command in (f"git --git-dir={work}/.git push backup feat/x",
                        f"git --git-dir {work}/.git --work-tree {fake} push backup feat/x",
                        f"GIT_DIR={work}/.git git push backup feat/x"):
            with self.subTest(command=command):
                self.assertRefused(command, "push-mirror", cwd=fake)
        self.assertRefused(f"git --git-dir={work}/.git push origin HEAD:main", "merge", cwd=fake)

    def test_default_branch_from_origin_head_else_forge_toml_else_main(self) -> None:
        repos = Repos(self.base / "r")
        repos.git("update-ref", "refs/remotes/origin/trunk", "HEAD")
        repos.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
        self.assertRefused("git push origin HEAD:trunk", "merge", cwd=repos.work)
        self.assertAllowed("git push origin HEAD:main", cwd=repos.work)
        named = Repos(self.base / "s", forge='repo = "o/r"\ndefault_branch = "develop"\n')
        self.assertRefused("git push origin HEAD:develop", "merge", cwd=named.work)
        self.assertAllowed("git push origin HEAD:main", cwd=named.work)
        plain = Repos(self.base / "t", forge=None)
        self.assertRefused("git push origin HEAD:main", "merge", cwd=plain.work)
        self.assertAllowed("git push origin HEAD:develop", cwd=plain.work)

    def kubeconfig(self, name: str, current: str | None) -> Path:
        path = self.base / name
        lines = ["apiVersion: v1", "clusters:", "- cluster:", "    server: https://example.invalid",
                 "  name: k8s-prod-eu", "- cluster:", "    server: https://example.invalid", "  name: k8s-staging",
                 "contexts:", "- context:", "    cluster: k8s-prod-eu", "    user: u", "  name: app-production",
                 "- context:", "    cluster: k8s-staging", "    user: u", "  name: app-staging",
                 "- context:", "    cluster: k8s-prod-eu", "    namespace: x", "  name: blue",
                 f"current-context: {current or ''}", "kind: Config", "users:", "- name: u", "  user:",
                 "    token: REDACTED-FIXTURE"]
        path.write_text("\n".join(lines) + "\n")
        return path

    def test_kube_production_contexts(self) -> None:
        uat = self.kubeconfig("uat.yaml", "app-staging")
        prod = self.kubeconfig("prod.yaml", "app-production")
        empty = self.kubeconfig("empty.yaml", None)
        for command in ("kubectl --context app-production get pods", "kubectl get pods --context=app-production",
                        "helm --kube-context app-production list", "helm list --kube-context=app-production",
                        "kubectl --context blue get pods",  # the context's cluster is a production one
                        "kubectl --cluster k8s-prod-eu get ns",
                        f"kubectl --kubeconfig {prod} get pods", f"KUBECONFIG={prod} kubectl get pods",
                        f"env KUBECONFIG={empty}:{prod} helm status x", "HELM_KUBECONTEXT=app-production helm list"):
            self.assertRefused(command, "kube-production", KUBECONFIG=str(uat))
        for command in ("kubectl get pods", "kubectl --context app-staging get pods", "kubectl config get-contexts",
                        "kubectl config use-context app-production", "kubectl version --client",
                        "helm repo update", "helm template x ./chart", "kubectl --help", "kubectl"):
            self.assertAllowed(command, KUBECONFIG=str(uat))
        # The current context of the effective kubeconfig: KUBECONFIG, else ~/.kube/config.
        self.assertRefused("kubectl -n app get pods", "kube-production", KUBECONFIG=str(prod))
        self.assertAllowed("kubectl get pods", KUBECONFIG=str(empty))
        (self.home / ".kube").mkdir()
        (self.home / ".kube/config").write_text(prod.read_text())
        self.assertRefused("kubectl get pods", "kube-production")
        self.assertAllowed("kubectl get pods", allow="kube-production")

    def test_lexer(self) -> None:
        lex = lane_authority.lex
        _lex = lane_authority._lex
        self.assertEqual(lex("a 'b c' \"d $(e f) g\" h\\ i"), [["e", "f"], ["a", "b c", "d $(e f) g", "h i"]])
        self.assertEqual(lex("a && b || c; d | e & f\ng"), [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"]])
        self.assertEqual(lex("cmd > out 2>&1 < in &>> log x"), [["cmd", "x"]])
        self.assertEqual(lex("cat <<-EOF | wc\n\tbody\n\tEOF\nnext"), [["cat"], ["wc"], ["next"]])
        self.assertEqual(lex("echo $((1 + 2)) # trailing"), [["echo", "$((1 + 2))"]])
        self.assertEqual(lex("cmd |& tee"), [["cmd"], ["tee"]])
        for non_bg in ("a && b", "cmd 2>&1", "cmd >&2", "exec 3>&-", "cmd <&0", "cmd <&-", "cmd &>log", "cmd &>>log",
                       "cmd |& tee", "[[ a && b ]]", 'curl "https://example.com?a=1&b=2"',
                       "curl 'https://example.com?a=1&b=2'", 'echo "&"', "echo '&'", r"echo a\&b",
                       "echo $((1 & 2))", "echo $(( (1 & 2) + 3 ))", "case x in a) echo 1;& b) echo 2;;& esac",
                       "cat <<'EOF'\nsleep 1 &\nEOF\necho ok", "# sleep 1 &",
                       "echo ${x//&/and}", "echo ${x:-${y//&/and}}", "echo ${x//'}'/&}", r"echo ${x//$'\''/&}",
                       r"echo $'a\'&'", r"echo $'a\\b\'&'",
                       "(( x = a & b ))", "(( (a & b) + (c & d) ))", "if (( x & 1 )); then echo ok; fi",
                       "for (( i = 0; i < (a & b); i++ )); do echo $i; done",
                       "echo ${x:-'$(sleep 1 &)'}", r"echo ${x:-\$(sleep 1 &)}", "echo ${x:-$'$(a &)'}",
                       'echo "$((1 & 2))"', "echo $((1+2))", "((1+2))"):
            self.assertFalse(_lex(non_bg)[1], f"expected non-background: {non_bg!r}")
        # case patterns are no commands; $'...' escapes decode; each word keeps how its parts were quoted.
        self.assertEqual(lex("case x in a|b) echo 1;; *) echo 2;; esac"), [["case", "x", "in"], ["echo", "1"],
                                                                            ["echo", "2"], ["esac"]])
        self.assertEqual(lex("case $x in\n (a) echo 1 ;;\n *.sh) echo 2\nesac; next"),
                         [["case", "$x", "in"], ["echo", "1"], ["echo", "2"], ["esac"], ["next"]])
        self.assertEqual(lex(r"echo $'a\tb\x41\101\cA\q'"), [["echo", "a\tbAA\x01\\q"]])
        words = lex('cmd "$A" $B "" \'$C\' x"$@"y "$@"')[0]
        self.assertEqual([word.parts for word in words[1:4]], [(("$A", "dq"),), (("$B", "raw"),), (("", "dq"),)])
        variables = {"A": "a b", "B": "c d"}
        self.assertEqual([lane_authority.readings(word, variables) for word in words[1:]],
                         [(["a b"], ["a b"]), (["c d"], ["c", "d"]), ([""], [""]), (["$C"], ["$C"]),
                          (["x$@y"], ["x$@y"]), (["$@"], [])])
        for text in ("case x in a", "case x in a) echo", "case x in a; b) echo;; esac", "case x y) echo;; esac",
                     "echo $'a\\0b'"):
            with self.assertRaises(lane_authority.Uncheckable, msg=text):
                _lex(text)
        for bg in ("cmd &", "cmd&", "cmd & other", "(cmd &)", "{ cmd & }", "nohup cmd &", "$(cmd &)", "`cmd &`",
                   'echo "$(cmd &)"', 'echo "`cmd &`"', "cmd 2>&1 &", "cmd 2>&1&", "cmd &>log &", "diff <(cmd &) a",
                   "echo ${x//&/and} &", r"echo $'a\\' &", "(( x = a & b )) &", "((sleep 1 &) && echo hi)",
                   # Substitutions inside ${...} and arithmetic run, so their `&` counts.
                   "echo ${x:-$(sleep 1 &)}", "echo ${x:-`sleep 1 &`}", 'echo ${x:-"$(sleep 1 &)"}',
                   "echo ${x:-${y:-$(sleep 1 &)}}", "echo $(( $(sleep 1 &) + 1 ))", "(( $(sleep 1 &) ))",
                   # `$((cmd &); other)` is a command substitution holding a subshell, not arithmetic.
                   "echo $((sleep 1 &); echo hi)", 'echo "$((sleep 1 &); echo hi)"'):
            self.assertTrue(_lex(bg)[1], f"expected background &: {bg!r}")
        self.assertEqual(lex("echo ${x:-$(gh pr merge 1)}"), [["gh", "pr", "merge", "1"], ["echo", "${x:-$(gh pr merge 1)}"]])
        self.assertEqual(lex("echo ${x:-`gh pr merge 1`}"), [["gh", "pr", "merge", "1"], ["echo", "${x:-`gh pr merge 1`}"]])
        self.assertEqual(lex("echo $((gh pr merge 1); true)"), [["gh", "pr", "merge", "1"], ["true"], ["echo", "$((gh pr merge 1); true)"]])
        self.assertEqual(lex("echo $((1 + 2))"), [["echo", "$((1 + 2))"]])

    def test_background_ampersand_refusal_and_per_harness_guidance(self) -> None:
        """Backgrounding `&` is refused with per-harness guidance across all 4 harnesses, inside a lane and in a
        coordinator (LOOMATIC_LANE unset), while harmless `&` operators and quoted/escaped `&` are allowed; a
        coordinator gets no capability check."""
        from harness_config import LANE_BG_PREFILTER_ERE, LANE_GUARD, lane_guard_command

        installed = self.home / LANE_GUARD
        install_guard(installed)

        # Harmless `&`-like operators: allowed AND must NOT spawn python3 via the two-tier sh prefilter.
        prefilter_skipped_allowed = (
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
        )
        # Quoted/escaped/heredoc/comment/parameter/ANSI-C/arithmetic `&`: allowed by the lexer.
        lexer_allowed = (
            'curl "https://example.com?a=1&b=2"',
            "curl 'https://example.com?a=1&b=2'",
            'echo "&"',
            "echo '&'",
            r"echo a\&b",
            "cat <<'EOF'\nsleep 1 &\nEOF",
            "# sleep 1 &",
            "echo $((1 & 2))",
            "echo ${x//&/and}",
            "echo ${x:-${y//&/and}}",
            r"echo $'a\'&'",
            "(( x = a & b ))",
            # Inside a `bash -c` string the lexer reads the script: a quoted `&` there is no backgrounding.
            """bash -c 'curl "https://example.com?a=1&b=2"'""",
            "sh -c 'echo \"&\"'",
        )
        # Backgrounding `&` at top level and nested: refused across all harnesses.
        refused_fixtures = (
            "cmd &",
            "cmd & other",
            "(cmd &)",
            "{ cmd & }",
            "nohup cmd &",
            "sh -c 'cmd &'",
            "sh -c $'sleep 1 &'",
            'bash -lc "sleep 1 &"',
            "$(cmd &)",
            "`cmd &`",
            "cmd 2>&1 &",
            "cmd 2>&1&",
            "eval 'sleep 1 &'",
            'echo "$(cmd &)"',
            "echo ${x:-$(sleep 1 &)}",
            "echo ${x:-`sleep 1 &`}",
            "echo $((sleep 1 &); echo hi)",
            'echo "$((sleep 1 &); echo hi)"',
            # Options before `-c` (`-o` value, combined `-euo`, `--long`) do not hide the script.
            "bash -o pipefail -c 'sleep 1 &'",
            "bash -euo pipefail -c 'sleep 1 &'",
            "bash --noprofile -c 'sleep 1 &'",
        )
        # A coordinator's reading skips what it cannot read instead of refusing it: a later `&` is still found.
        coordinator_refused = (
            "\"$UNKNOWN\" x; sh -c 'sleep 1 &'",
            "gh pr merge 1; sh -c 'sleep 1 &'",
            "git push --force origin main & echo done",
        )
        # A coordinator holds every capability and is never refused for text the guard cannot read.
        coordinator_allowed = (
            "gh pr merge 1",
            "git push --force origin main",
            "forge-task finish 5",
            "kubectl --context app-production get pods",
            "\"$UNKNOWN\" x",
            "fish -c 'echo hi'",
        )
        guidance_tokens = {
            "claude": ("mux-job", "mux-service", "run_in_background"),
            "codex": ("mux-job", "mux-service", "write_stdin"),
            "agy": ("mux-job", "mux-service", "WaitMsBeforeAsync"),
            "pi": ("mux-job", "mux-service", "job_wait"),
        }
        lane_phrase = "Lane lane-x cannot background commands with `&`"
        coordinator_phrase = "Root sessions do not background commands with `&`"

        self.assertEqual(LANE_BG_PREFILTER_ERE, r"(^|[^&><|;])&([^&>]|$)")
        # Direct refusal_reason checks: in a lane (all capabilities granted, a shadowed second cmd) and outside.
        outside_env = clean_env(HOME=str(self.home))
        for command in refused_fixtures:
            self.assertRegex(command, LANE_BG_PREFILTER, f"refusal fixture must hit tier-2 regex: {command!r}")
            reason = self.reason(command, allow="merge,forge-ready,forge-finish,push-mirror,kube-production")
            self.assertIn(lane_phrase, reason or "", command)
            for harness in (None, *guidance_tokens):
                reason = lane_authority.refusal_reason(command, str(self.base), outside_env, harness=harness)
                self.assertIn(coordinator_phrase, reason or "", (harness, command))
                self.assertNotIn("Lane ", reason or "")
                for token in guidance_tokens.get(harness or "", ("mux-job", "mux-service")):
                    self.assertIn(token, reason or "", (harness, command))
        self.assertIsNotNone(self.reason("gh pr merge 1; sh -c 'sleep 1 &'", allow="merge"))
        for command in prefilter_skipped_allowed:
            self.assertIsNone(LANE_BG_PREFILTER.search(command), command)
        for command in (*prefilter_skipped_allowed, *lexer_allowed):
            self.assertAllowed(command)
            self.assertIsNone(lane_authority.refusal_reason(command, str(self.base), outside_env), command)
        for command in coordinator_refused:
            self.assertIn(coordinator_phrase, lane_authority.refusal_reason(command, str(self.base), outside_env) or "",
                          command)
        for command in coordinator_allowed:
            self.assertIsNone(lane_authority.refusal_reason(command, str(self.base), outside_env), command)

        # End-to-end through the real shell hook commands (claude, codex, agy) with a python3 spy, in a lane and in
        # a coordinator: every fixture above was checked in-process; run representative fixtures per category through
        # each shell/harness hook and Pi adapter.
        hook_prefilter_skipped = ("a && b", "cmd 2>&1")
        hook_lexer_allowed = (
            'curl "https://example.com?a=1&b=2"',
            "cat <<'EOF'\nsleep 1 &\nEOF",
        )
        hook_refused = (
            "cmd &",
            "sh -c 'cmd &'",
            "bash -o pipefail -c 'sleep 1 &'",
        )
        hook_coordinator_allowed = ("gh pr merge 1",)
        hook_coordinator_refused = ("gh pr merge 1; sh -c 'sleep 1 &'",)

        spy_dir, spy_log = self._python_spy()
        path = f"{spy_dir}:{os.environ.get('PATH', '')}"
        sessions = (("lane", lane_phrase, clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x",
                                                    LOOMATIC_LANE_ALLOW="", PATH=path)),
                    ("coordinator", coordinator_phrase, clean_env(HOME=str(self.home), PATH=path)))
        shells = [shell for shell in ("/bin/sh", "/bin/dash") if os.path.exists(shell)]

        def hook(shell: str, harness: str, command: str, env: dict[str, str]) -> subprocess.CompletedProcess[str]:
            result = subprocess.run([shell, "-c", lane_guard_command(self.home, harness)],
                                    input=self._hook_payload(harness, command, self.base),
                                    capture_output=True, text=True, env=env)
            self.assertEqual(result.returncode, 0, (shell, harness, command, result.stderr))
            return result

        def assert_passed(result: subprocess.CompletedProcess[str], harness: str, label: object) -> None:
            if harness == "agy":
                self.assertEqual(json.loads(result.stdout), {"decision": "ask"}, label)
            else:
                self.assertEqual(result.stdout, "", label)

        def denial(result: subprocess.CompletedProcess[str], harness: str, label: object) -> str:
            body = json.loads(result.stdout)
            if harness == "agy":
                self.assertEqual(body["decision"], "deny", label)
                return body["reason"]
            decision = body["hookSpecificOutput"]
            self.assertEqual(decision["permissionDecision"], "deny", label)
            return decision["permissionDecisionReason"]

        for shell in shells:
            for harness in ("claude", "codex", "agy"):
                for session, phrase, env in sessions:
                    label = (shell, harness, session)
                    # 1. Safe `&` operators must NOT spawn python3 and agy must answer {"decision":"ask"}.
                    spy_log.unlink(missing_ok=True)
                    for command in hook_prefilter_skipped:
                        assert_passed(hook(shell, harness, command, env), harness, (*label, command))
                    self.assertFalse(spy_log.exists(), f"{label} spawned python3 on harmless & operator")

                    # 2. Quoted/escaped/heredoc `&`: allowed end-to-end (agy answers ask, claude/codex silent).
                    for command in hook_lexer_allowed:
                        assert_passed(hook(shell, harness, command, env), harness, (*label, command))

                    # 3. Refused background `&` fixtures: spawn python3 and return deny with per-harness guidance.
                    for command in hook_refused:
                        spy_log.unlink(missing_ok=True)
                        reason = denial(hook(shell, harness, command, env), harness, (*label, command))
                        self.assertTrue(spy_log.exists(), f"{label} prefilter missed bg fixture: {command!r}")
                        self.assertIn(phrase, reason)
                        for token in guidance_tokens[harness]:
                            self.assertIn(token, reason, (*label, command))

                # 4. A coordinator: capability keywords never spawn python3 (no tier 1), the `&` rule alone applies.
                coordinator_env = sessions[1][2]
                spy_log.unlink(missing_ok=True)
                for command in hook_coordinator_allowed:
                    assert_passed(hook(shell, harness, command, coordinator_env), harness, (shell, harness, command))
                self.assertFalse(spy_log.exists(), f"{shell}/{harness} spawned python3 on a coordinator keyword")
                for command in hook_coordinator_refused:
                    reason = denial(hook(shell, harness, command, coordinator_env), harness, (shell, harness, command))
                    self.assertIn(coordinator_phrase, reason)

        # Pi adapter direct checks across the representative fixture subset (full Pi extension tested in
        # test_pi_lane_authority.mjs).
        for session, phrase, lane_vars in (("lane", lane_phrase, {"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": ""}),
                                           ("coordinator", coordinator_phrase, {})):
            for command in (*hook_prefilter_skipped, *hook_lexer_allowed):
                reply = json.loads(self.run_adapter("pi", {"command": command, "cwd": str(self.base)}, **lane_vars).stdout)
                self.assertEqual(reply, {"block": False, "reason": ""}, (session, command))
            for command in hook_refused:
                reply = json.loads(self.run_adapter("pi", {"command": command, "cwd": str(self.base)}, **lane_vars).stdout)
                self.assertTrue(reply["block"], (session, command))
                self.assertIn(phrase, reply["reason"])
                for token in guidance_tokens["pi"]:
                    self.assertIn(token, reply["reason"], ("pi", session, command))
        for command in coordinator_allowed:
            reply = json.loads(self.run_adapter("pi", {"command": command, "cwd": str(self.base)}).stdout)
            self.assertEqual(reply, {"block": False, "reason": ""}, command)

    def test_agy_go_json_escaped_ampersand_prefilter(self) -> None:
        """Go encoding/json (used by agy) escapes `&` as `\\u0026` (and `<`/`>` as `\\u003c`/`\\u003e`).
        The agy hook decodes them before the backgrounding `&` regex, in a lane and in a coordinator: `sleep 1 &`
        reaches python3 and is refused, `a && b` / `cmd 2>&1` / `cat <&0` answer `ask` without spawning python3,
        and literal `u0026` without backslash skips python3."""
        from harness_config import LANE_GUARD, lane_guard_command

        installed = self.home / LANE_GUARD
        install_guard(installed)
        spy_dir, spy_log = self._python_spy()
        path = f"{spy_dir}:{os.environ.get('PATH', '')}"
        sessions = (("lane", clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="", PATH=path)),
                    ("coordinator", clean_env(HOME=str(self.home), PATH=path)))
        hook_cmd = lane_guard_command(self.home, "agy")
        shells = [shell for shell in ("/bin/sh", "/bin/dash") if os.path.exists(shell)]

        def go_escape(payload: str) -> str:
            return payload.replace("&", "\\u0026").replace("<", "\\u003c").replace(">", "\\u003e")

        for shell in shells:
            for session, env in sessions:
                # Refused background `&` encoded as `\u0026`.
                for refused in ("sleep 1 &", "sh -c 'cmd 2>&1 &'"):
                    spy_log.unlink(missing_ok=True)
                    refused_payload = go_escape(self._hook_payload("agy", refused, self.base))
                    self.assertNotIn("&", refused_payload)
                    self.assertIn("\\u0026", refused_payload)
                    res = subprocess.run([shell, "-c", hook_cmd], input=refused_payload,
                                         capture_output=True, text=True, env=env)
                    self.assertEqual(res.returncode, 0, (shell, session, res.stderr))
                    self.assertTrue(spy_log.exists(), f"{shell}/agy/{session} prefilter missed \\u0026 payload")
                    body = json.loads(res.stdout)
                    self.assertEqual(body["decision"], "deny", (shell, session, body))
                    self.assertIn("background commands with `&`", body["reason"])
                    self.assertIn("WaitMsBeforeAsync", body["reason"])

                # Allowed `&` operators encoded as `\u0026` (and `\u003e`, `\u003c`): no python3.
                spy_log.unlink(missing_ok=True)
                for allowed_cmd in ("a && b", "cmd 2>&1", "cat <&0", "cmd &>log"):
                    allowed_payload = go_escape(self._hook_payload("agy", allowed_cmd, self.base))
                    self.assertNotIn("&", allowed_payload)
                    res = subprocess.run([shell, "-c", hook_cmd], input=allowed_payload,
                                         capture_output=True, text=True, env=env)
                    self.assertEqual(res.returncode, 0, (shell, session, allowed_cmd, res.stderr))
                    self.assertEqual(json.loads(res.stdout), {"decision": "ask"}, (shell, session, allowed_cmd))
                self.assertFalse(spy_log.exists(), f"{shell}/agy/{session} spawned python3 on an escaped && or >&")

                # A quoted escaped `&` reaches python3 (a candidate), which allows it.
                quoted = go_escape(self._hook_payload("agy", 'curl "https://example.com?a=1&b=2"', self.base))
                res = subprocess.run([shell, "-c", hook_cmd], input=quoted, capture_output=True, text=True, env=env)
                self.assertEqual(json.loads(res.stdout), {"decision": "ask"}, (shell, session))

                # Plain `u0026` without backslash does NOT trigger python3.
                spy_log.unlink(missing_ok=True)
                plain_payload = self._hook_payload("agy", "echo u0026", self.base)
                res = subprocess.run([shell, "-c", hook_cmd], input=plain_payload,
                                     capture_output=True, text=True, env=env)
                self.assertEqual(res.returncode, 0, (shell, session, res.stderr))
                self.assertEqual(json.loads(res.stdout), {"decision": "ask"})
                self.assertFalse(spy_log.exists(), f"{shell}/agy/{session} spawned python3 on plain u0026")

    def test_rendered_hook_commands_pass_shellcheck_sh(self) -> None:
        from harness_config import lane_guard_command
        shellcheck = shutil.which("shellcheck")
        if not shellcheck:
            self.skipTest("shellcheck not installed")
        for harness in ("claude", "codex", "agy"):
            cmd = lane_guard_command(self.home, harness)
            result = subprocess.run([shellcheck, "-s", "sh", "-"], input=cmd + "\n",
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, f"shellcheck failed for {harness}:\n{result.stdout}{result.stderr}")

    def run_adapter(self, harness: str, payload: object, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(GUARD), harness], input=json.dumps(payload),
                              capture_output=True, text=True, timeout=30,
                              env=clean_env(HOME=str(self.home), **env))

    def test_hook_adapters(self) -> None:
        lane = {"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": "forge-ready"}
        hook = {"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": str(self.base),
                "tool_input": {"command": "gh pr merge 1"}}
        for harness in ("claude", "codex"):
            result = self.run_adapter(harness, hook, **lane)
            self.assertEqual(result.returncode, 0, result.stderr)
            decision = json.loads(result.stdout)["hookSpecificOutput"]
            self.assertEqual((decision["hookEventName"], decision["permissionDecision"]), ("PreToolUse", "deny"))
            self.assertIn("merge capability", decision["permissionDecisionReason"])
            self.assertEqual(self.run_adapter(harness, hook).stdout, "", "outside a lane: silent allow")
            allowed = {**hook, "tool_input": {"command": "gh pr view 1"}}
            self.assertEqual(self.run_adapter(harness, allowed, **lane).stdout, "")
        agy = {"toolCall": {"name": "run_command", "args": {"CommandLine": "gh pr merge 1", "Cwd": str(self.base)}},
               "workspacePaths": [str(self.base)]}
        self.assertEqual(json.loads(self.run_adapter("agy", agy, **lane).stdout)["decision"], "deny")
        # Allowing means an explicit `ask`, never `{}`: agy 1.5.25+ fails a user hook open without a valid decision.
        self.assertEqual(json.loads(self.run_adapter("agy", agy).stdout), {"decision": "ask"})
        # A payload naming no command: refused inside a lane (fail closed), allowed (`ask`) outside one.
        empty = json.loads(self.run_adapter("agy", {"toolCall": {}}, **lane).stdout)
        self.assertEqual(empty["decision"], "deny")
        self.assertIn("found no command in the hook's payload", empty["reason"])
        self.assertEqual(json.loads(self.run_adapter("agy", {"toolCall": {}}).stdout), {"decision": "ask"})
        allowed_agy = {**agy, "toolCall": {"name": "run_command", "args": {"CommandLine": "gh pr view 1"}}}
        self.assertEqual(json.loads(self.run_adapter("agy", allowed_agy, **lane).stdout), {"decision": "ask"})
        pi = {"command": "gh pr merge 1", "cwd": str(self.base)}
        self.assertTrue(json.loads(self.run_adapter("pi", pi, **lane).stdout)["block"])
        self.assertEqual(json.loads(self.run_adapter("pi", pi).stdout), {"block": False, "reason": ""})
        # A gated command after shell options before `-c`, through every harness adapter.
        for command in SHELL_OPTION_MERGE_FIXTURES:
            for harness in ("claude", "codex"):
                payload = {**hook, "tool_input": {"command": command}}
                decision = json.loads(self.run_adapter(harness, payload, **lane).stdout)["hookSpecificOutput"]
                self.assertEqual(decision["permissionDecision"], "deny", (harness, command))
                self.assertIn("merge capability", decision["permissionDecisionReason"])
                self.assertEqual(self.run_adapter(harness, payload).stdout, "", (harness, command))
            payload = {**agy, "toolCall": {"name": "run_command", "args": {"CommandLine": command, "Cwd": str(self.base)}}}
            self.assertEqual(json.loads(self.run_adapter("agy", payload, **lane).stdout)["decision"], "deny", command)
            self.assertEqual(json.loads(self.run_adapter("agy", payload).stdout), {"decision": "ask"}, command)
            payload = {"command": command, "cwd": str(self.base)}
            self.assertTrue(json.loads(self.run_adapter("pi", payload, **lane).stdout)["block"], command)
            self.assertEqual(json.loads(self.run_adapter("pi", payload).stdout), {"block": False, "reason": ""})
        # Garbage in: refused inside a lane (fail closed, principle 6), never blocks outside one.
        for harness in ("claude", "codex", "agy", "pi"):
            inside = subprocess.run([sys.executable, str(GUARD), harness], input="not json", capture_output=True,
                                    text=True, env=clean_env(HOME=str(self.home), **lane))
            self.assertEqual(inside.returncode, 0)
            self.assertIn("could not read the hook's payload", inside.stdout)
            self.assertTrue("deny" in inside.stdout or '"block": true' in inside.stdout, harness)
            outside = subprocess.run([sys.executable, str(GUARD), harness], input="not json", capture_output=True,
                                     text=True, env=clean_env(HOME=str(self.home)))
            self.assertEqual(outside.returncode, 0)
            self.assertNotIn("deny", outside.stdout)
            self.assertNotIn('"block": true', outside.stdout)
            if harness == "agy":
                self.assertEqual(json.loads(outside.stdout), {"decision": "ask"})
        check = subprocess.run([sys.executable, str(GUARD), "check", "gh", "pr", "merge", "1"], capture_output=True,
                               text=True, env=clean_env(HOME=str(self.home), **lane))
        self.assertEqual(check.returncode, 1)
        self.assertIn("merge capability", check.stdout)

    def test_managed_hook_commands_are_fast_noops_outside_a_lane(self) -> None:
        """Outside a lane, or for a command the prefilter skips, a hook answers neutrally without the guard; inside a
        lane, a command the prefilter sends to a missing guard is refused (principle 6, fail closed: more in
        scripts/test_lane_guard_fail_closed.py)."""
        from harness_config import GUARD_ABSENT, GUARD_FAILED, lane_guard_command, lane_guard_problem
        for harness in ("claude", "codex", "agy"):
            command = lane_guard_command(self.home, harness)
            payload = json.dumps({"tool_input": {"command": "gh pr merge 1"}, "cwd": str(self.base)})
            skipped = json.dumps({"tool_input": {"command": "ls"}, "cwd": str(self.base)})
            outside = subprocess.run(["sh", "-c", command], input=payload, capture_output=True, text=True,
                                     env=clean_env(HOME=str(self.home)))
            skip = subprocess.run(["sh", "-c", command], input=skipped, capture_output=True, text=True,
                                  env=clean_env(HOME=str(self.home), LOOMATIC_LANE="l"))
            for result in (outside, skip):
                self.assertEqual(result.returncode, 0, harness)
                self.assertEqual(result.stdout.strip(), '{"decision":"ask"}' if harness == "agy" else "")
            missing = subprocess.run(["sh", "-c", command], input=payload, capture_output=True, text=True,
                                     env=clean_env(HOME=str(self.home), LOOMATIC_LANE="l"))
            if harness == "agy":
                self.assertEqual(json.loads(missing.stdout), {"decision": "deny",
                                                              "reason": lane_guard_problem(self.home, GUARD_ABSENT)})
            else:
                self.assertEqual(missing.returncode, 2, harness)
                self.assertIn(lane_guard_problem(self.home, GUARD_ABSENT), missing.stderr)
        # A guard that fails before answering still yields a decision for Antigravity: `ask` when the prefilter skips
        # the command, a deny naming the failure when it sends it to the guard (tier 1 and tier 2).
        broken = self.home / ".local/lib/mux/lane_authority.py"
        broken.parent.mkdir(parents=True, exist_ok=True)
        broken.write_text("raise SystemExit(3)\n")
        failed = {"decision": "deny", "reason": lane_guard_problem(self.home, GUARD_FAILED)}
        try:
            for payload, expected in (
                ("{}", {"decision": "ask"}),
                (json.dumps({"toolCall": {"args": {"CommandLine": "a && b 2>&1"}}}), {"decision": "ask"}),
                (json.dumps({"toolCall": {"args": {"CommandLine": "gh pr merge 1"}}}), failed),
                (json.dumps({"toolCall": {"args": {"CommandLine": "sleep 1 &"}}}), failed),
                (json.dumps({"toolCall": {"args": {"CommandLine": "sleep 1 &"}}}).replace("&", "\\u0026"), failed),
            ):
                crashed = subprocess.run(["sh", "-c", lane_guard_command(self.home, "agy")], input=payload,
                                         capture_output=True, text=True,
                                         env=clean_env(HOME=str(self.home), LOOMATIC_LANE="l"))
                self.assertEqual((crashed.returncode, json.loads(crashed.stdout)), (0, expected), payload)
        finally:
            broken.unlink()

    def test_codex_runs_the_guard_fail_closed_and_only_codex(self) -> None:
        """Codex 0.173+ `onFailure: "block"`: a guard that crashes inside a lane on a matching command (tier 1 or
        tier 2), or in a coordinator on a backgrounding `&` candidate, exits non-zero, which Codex turns into a denied
        command; a coordinator's capability keyword or a prefilter-skipped command (including harmless `&&` / `2>&1`)
        never runs the same broken guard. Claude Code keeps its shape."""
        from harness_config import LANE_GUARD, lane_guard_command, lane_guard_hooks
        (codex,) = lane_guard_hooks(self.home, "codex")["PreToolUse"]["hooks"]
        (claude,) = lane_guard_hooks(self.home, "claude")["PreToolUse"]["hooks"]
        self.assertEqual(codex, {"type": "command", "command": lane_guard_command(self.home, "codex"), "timeout": 15,
                                 "onFailure": "block"})
        self.assertEqual(claude, {"type": "command", "command": lane_guard_command(self.home, "claude"), "timeout": 15})
        broken = self.home / LANE_GUARD
        broken.parent.mkdir(parents=True, exist_ok=True)
        broken.write_text("raise SystemExit(3)\n")
        matching_kw = json.dumps({"tool_input": {"command": "gh pr merge 1"}, "cwd": str(self.base)})
        matching_bg = json.dumps({"tool_input": {"command": "sleep 1 &"}, "cwd": str(self.base)})
        skipped_plain = json.dumps({"tool_input": {"command": "ls"}, "cwd": str(self.base)})
        skipped_amp = json.dumps({"tool_input": {"command": "a && cmd 2>&1"}, "cwd": str(self.base)})
        try:
            inside_kw = subprocess.run(["sh", "-c", codex["command"]], input=matching_kw, capture_output=True, text=True,
                                       env=clean_env(HOME=str(self.home), LOOMATIC_LANE="l"))
            inside_bg = subprocess.run(["sh", "-c", codex["command"]], input=matching_bg, capture_output=True, text=True,
                                       env=clean_env(HOME=str(self.home), LOOMATIC_LANE="l"))
            inside_skip = subprocess.run(["sh", "-c", codex["command"]], input=skipped_plain, capture_output=True,
                                         text=True, env=clean_env(HOME=str(self.home), LOOMATIC_LANE="l"))
            inside_skip_amp = subprocess.run(["sh", "-c", codex["command"]], input=skipped_amp, capture_output=True,
                                             text=True, env=clean_env(HOME=str(self.home), LOOMATIC_LANE="l"))
            outside = subprocess.run(["sh", "-c", codex["command"]], input=matching_kw, capture_output=True, text=True,
                                     env=clean_env(HOME=str(self.home)))
            outside_bg = subprocess.run(["sh", "-c", codex["command"]], input=matching_bg, capture_output=True,
                                        text=True, env=clean_env(HOME=str(self.home)))
            outside_skip_amp = subprocess.run(["sh", "-c", codex["command"]], input=skipped_amp, capture_output=True,
                                              text=True, env=clean_env(HOME=str(self.home)))
        finally:
            broken.unlink()
        # Inside a lane the hook command itself refuses a crashed guard (exit 2, the cause on stderr), which Claude
        # Code would otherwise treat as a non-blocking error; Codex's onFailure blocks it either way.
        from harness_config import GUARD_FAILED, lane_guard_problem
        for inside in (inside_kw, inside_bg):
            self.assertEqual((inside.returncode, inside.stdout), (2, ""))
            self.assertIn(lane_guard_problem(self.home, GUARD_FAILED), inside.stderr)
        self.assertEqual((inside_skip.returncode, inside_skip.stdout), (0, ""))
        self.assertEqual((inside_skip_amp.returncode, inside_skip_amp.stdout), (0, ""))
        self.assertEqual((outside.returncode, outside.stdout), (0, ""))
        # A coordinator runs the guard for a backgrounding `&` candidate only, fail-closed too.
        self.assertEqual(outside_bg.returncode, 3)
        self.assertEqual((outside_skip_amp.returncode, outside_skip_amp.stdout), (0, ""))

    def _python_spy(self) -> tuple[Path, Path]:
        """A python3 that records every invocation and delegates to sys.executable: the recorded interpreter the
        hooks run, and first on PATH (the directory returned) so a hook that ran a bare python3 is seen too."""
        spy_dir = self.base / "spy-bin"
        spy_dir.mkdir(exist_ok=True)
        log = self.base / "python-spy.log"
        log.unlink(missing_ok=True)
        shim = spy_dir / "python3"
        shim.write_text(f"#!/bin/sh\necho \"$*\" >> '{log}'\nexec '{sys.executable}' \"$@\"\n")
        shim.chmod(0o755)
        self.record_python(shim)
        return spy_dir, log

    def _hook_payload(self, harness: str, command: str, cwd: Path) -> str:
        if harness == "agy":
            return json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": command, "Cwd": str(cwd)}},
                               "workspacePaths": [str(cwd)]})
        return json.dumps({"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": str(cwd),
                           "tool_input": {"command": command}})

    def test_prefilter_matches_every_refusal_fixture_and_skips_safe_commands(self) -> None:
        from harness_config import LANE_GUARD, LANE_PREFILTER_CASE, lane_guard_command
        self.assertEqual(LANE_PREFILTER_CASE, "*push*|*send-pack*|*merge*|*accept*|*forge*task*|*kubectl*|*helm*")
        pi_source = (ROOT / "pi/.pi/agent/packages/loomatic-core/lane-authority.ts").read_text()
        self.assertIn("/push|send-pack|merge|accept|forge[\\s\\S]*task|kubectl|helm/", pi_source)
        self.assertNotIn("spawnSync", pi_source)

        installed = self.home / LANE_GUARD
        install_guard(installed)
        repos = Repos(self.base / "prefilter-repo")
        repos.git("switch", "-q", "-c", "feat/x")
        prod_kube = self.kubeconfig("prefilter-prod.yaml", "app-production")
        spy_dir, spy_log = self._python_spy()
        spy_env = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="",
                            KUBECONFIG=str(prod_kube), PATH=f"{spy_dir}:{os.environ.get('PATH', '')}")

        # Safe commands inside a lane never spawn python3; agy prints {"decision":"ask"}.
        safe_commands = (
            "ls -la",
            "rg -n foo scripts/",
            "git status --short",
            'git commit -m "wip: keep fast"',
            'echo "a\'b\\"c\\\\d %s -n $(touch /nope)"\nline2',
        )
        for harness in ("claude", "codex", "agy"):
            hook_cmd = lane_guard_command(self.home, harness)
            for command in safe_commands:
                result = subprocess.run(["sh", "-c", hook_cmd], input=self._hook_payload(harness, command, repos.work),
                                        capture_output=True, text=True, env=spy_env)
                self.assertEqual(result.returncode, 0, (harness, command, result.stderr))
                if harness == "agy":
                    self.assertEqual(json.loads(result.stdout), {"decision": "ask"}, (harness, command))
                else:
                    self.assertEqual(result.stdout, "", (harness, command))
        self.assertFalse(spy_log.exists(), f"safe commands must not spawn python3: {spy_log.read_text() if spy_log.exists() else ''}")

        # Every guarded capability fixture hits the prefilter, invokes python3 and is denied across all harnesses.
        refusal_fixtures = (
            ("gh pr merge 1", "merge"),
            ("glab mr merge 4", "merge"),
            ("gh api -X PUT repos/o/r/pulls/5/merge", "merge"),
            ("git push origin HEAD:main", "merge"),
            ("git push backup main", "push-mirror"),
            ("git send-pack ../origin.git feat/x", "push-mirror"),  # no pre-push hook runs
            ("git http-push https://example.invalid/r.git feat/x", "push-mirror"),  # nor here: `*push*` holds it
            ("forge-task ready 5", "forge-ready"),
            ("python3 skills/forge-pr-workflow/scripts/forge_task.py finish 5 --head abc", "forge-finish"),
            ("kubectl --context app-production get pods", "kube-production"),
            ("helm --kube-context app-production list", "kube-production"),
        )
        for command, capability in refusal_fixtures:
            self.assertRegex(command, LANE_PREFILTER, command)
            for harness in ("claude", "codex", "agy"):
                spy_log.unlink(missing_ok=True)
                hook_cmd = lane_guard_command(self.home, harness)
                result = subprocess.run(["sh", "-c", hook_cmd], input=self._hook_payload(harness, command, repos.work),
                                        capture_output=True, text=True, env=spy_env)
                self.assertEqual(result.returncode, 0, (harness, command, result.stderr))
                self.assertTrue(spy_log.exists(), f"{harness} prefilter missed refusal fixture: {command}")
                if harness == "agy":
                    body = json.loads(result.stdout)
                    self.assertEqual(body["decision"], "deny", (harness, command))
                    self.assertIn(f"the {capability} capability", body["reason"])
                else:
                    decision = json.loads(result.stdout)["hookSpecificOutput"]
                    self.assertEqual(decision["permissionDecision"], "deny", (harness, command))
                    self.assertIn(f"the {capability} capability", decision["permissionDecisionReason"])

    def test_prefilter_accepted_gap_passes_without_spawning_python(self) -> None:
        """Accepted gap of the keyword prefilter: shell variable indirection (`X=pu; git ${X}sh`) bypasses the literal keyword
        prefilter without invoking python3, and is documented in mux/lib/lane_authority.py."""
        from harness_config import LANE_GUARD, lane_guard_command
        self.assertIn("X=pu; git ${X}sh", GUARD.read_text(), "accepted gap must be documented in lane_authority.py")

        installed = self.home / LANE_GUARD
        install_guard(installed)
        repos = Repos(self.base / "gap-repo")
        repos.git("switch", "-q", "-c", "feat/x")

        gap_command = "X=pu; git ${X}sh backup main"
        # The Python parser itself expands X and refuses the command, while the keyword prefilter lets it pass.
        self.assertIsNone(LANE_PREFILTER.search(gap_command))
        self.assertRefused(gap_command, "push-mirror", expect_prefilter=False, cwd=repos.work)

        spy_dir, spy_log = self._python_spy()
        spy_env = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="",
                            PATH=f"{spy_dir}:{os.environ.get('PATH', '')}")
        for harness in ("claude", "codex", "agy"):
            result = subprocess.run(["sh", "-c", lane_guard_command(self.home, harness)],
                                    input=self._hook_payload(harness, gap_command, repos.work),
                                    capture_output=True, text=True, env=spy_env)
            self.assertEqual(result.returncode, 0, (harness, result.stderr))
            if harness == "agy":
                self.assertEqual(json.loads(result.stdout), {"decision": "ask"}, harness)
            else:
                self.assertEqual(result.stdout, "", harness)
        self.assertFalse(spy_log.exists(), "documented gap command must pass the prefilter without spawning python3")

    def test_sync_leaves_exactly_one_authority_hook(self) -> None:
        """A repeated sync of Claude settings.json, Codex hooks.json and Antigravity hooks.json leaves exactly one
        authority hook in each (a duplicated managed group collapses, agy's named group is updated in place) and
        keeps the local hooks."""
        import antigravity_config
        import claude_config
        from bootstrap import BootstrapApp
        from harness_config import lane_guard_command

        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        local_claude = {"matcher": "Edit", "hooks": [{"type": "command", "command": "local-claude-check"}]}
        local_codex = {"matcher": "^apply_patch$", "hooks": [{"type": "command", "command": "local-codex-check"}]}
        herdr_agy = {"PreInvocation": [{"type": "command", "command": "herdr-agent-state.sh", "timeout": 10}]}
        claude_guard = {"matcher": "^Bash$", "hooks": [{"type": "command", "timeout": 15,
                                                        "command": lane_guard_command(self.home, "claude")}]}
        codex_guard = {"matcher": "^Bash$", "hooks": [{"type": "command", "timeout": 15, "onFailure": "block",
                                                       "command": lane_guard_command(self.home, "codex")}]}

        claude_path = self.home / ".claude/settings.json"
        claude_path.parent.mkdir(parents=True)
        claude_path.write_text(json.dumps({"hooks": {"PreToolUse": [local_claude, claude_guard, claude_guard]}}))
        codex_path = self.home / ".codex/hooks.json"
        codex_path.parent.mkdir(parents=True)
        codex_path.write_text(json.dumps({"hooks": {"PreToolUse": [local_codex, codex_guard, codex_guard]}}))
        agy_path = self.home / ".gemini/config/hooks.json"
        agy_path.parent.mkdir(parents=True)
        agy_path.write_text(json.dumps({
            "herdr": herdr_agy,
            antigravity_config.LANE_GROUP: {"PreToolUse": [{"matcher": "run_command", "hooks": [
                {"type": "command", "command": "an-earlier-guard-command agy", "timeout": 15}]}]},
        }))

        baseline = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
        spec = json.loads(json.dumps(claude_config.managed_projection(
            baseline, claude_config.retired_settings(ROOT / claude_config.RETIRED_SETTINGS))))
        self.assertEqual(claude_config.settings_drift(self.home, spec)["hooks"], {"PreToolUse": "changed"})

        app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=manifest, dry_run=False)
        for _ in range(2):
            with contextlib.redirect_stdout(io.StringIO()):
                app.apply_install(components=["claude", "orchestration", "antigravity"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)

        self.assertEqual(json.loads(claude_path.read_text())["hooks"]["PreToolUse"], [
            local_claude, claude_guard,
            claude_config.notify_hooks(self.home)["PreToolUse"],  # the root notifier's own group
            claude_config.foreground_advice_hooks(self.home)["PreToolUse"],  # the foreground advice group (#66)
        ])
        self.assertEqual(claude_config.settings_drift(self.home, spec)["hooks"], {})
        self.assertEqual(json.loads(codex_path.read_text())["hooks"]["PreToolUse"], [
            local_codex, codex_guard,
            claude_config.foreground_advice_hooks(self.home, "codex")["PreToolUse"],  # the foreground advice group (#75)
        ])
        agy_hooks = json.loads(agy_path.read_text())
        self.assertEqual(agy_hooks["herdr"], herdr_agy)
        self.assertEqual(agy_hooks[antigravity_config.LANE_GROUP], {"PreToolUse": [
            {"matcher": "run_command", "hooks": [{"type": "command", "command": lane_guard_command(self.home, "agy"),
                                                  "timeout": 15}]}]})

    def test_f7_gh_and_glab_graphql_and_obfuscated_rest_merges(self) -> None:
        """carbon-b F7: Guard.gh and Guard.glab must refuse GraphQL merge mutations and non-normalized or
        percent-encoded GitHub REST merge endpoints unless the lane holds merge; read-only GraphQL stays allowed."""
        merges = (
            'gh api graphql -f query=\'mutation { mergePullRequest(input: {pullRequestId: "PR_1"}) { pullRequest { merged } } }\'',
            'gh api graphql -F query=\'mutation { enablePullRequestAutoMerge(input: {pullRequestId: "PR_1"}) { pullRequest { id } } }\'',
            'glab api graphql -f query=\'mutation { mergeRequestAccept(input: {projectPath: "g/p", iid: "1"}) { mergeRequest { state } } }\'',
            "gh api -X PUT repos/o/r/pulls/12//merge",
            "gh api -X PUT repos/o/r/pulls/12/./merge",
            "gh api -X PUT repos/o/r/pulls/12/x/../merge",
            "gh api -X PUT repos/o/r/pulls/12/%6derge",
            "gh api -X PUT repos/o/r/%70ulls/12/merge",
        )
        for command in merges:
            with self.subTest(command=command):
                reason = self.reason(command)
                self.assertIsNotNone(reason, command)
                self.assertIn("lacks the merge capability", reason or "", command)
                self.assertAllowed(command, allow="merge")
        for benign in (
            "gh api graphql -f query='{ viewer { login } }'",
            "glab api graphql -f query='{ currentUser { username } }'",
        ):
            with self.subTest(benign=benign):
                self.assertAllowed(benign)


class HarnessLaneMarkerTests(unittest.TestCase):
    """Review of PR #160 (codex 2, gemini S2; PR-A2 folded in), after the rename: every installed harness hook (the
    lane guard's prefilter and its missing-interpreter answer, the lane session hook, the root notifier's gate, for
    Claude Code, Codex and Antigravity, and Codex's notify program) treats a session as a lane when LOOMATIC_LANE is
    set, whatever a former DOTFILES_LANE beside it says. Run end to end through sh, with a python3 spy as the recorded
    interpreter and the python3 on PATH. Mutation caught: any of them testing DOTFILES_LANE again, or LOOMATIC_LANE
    not at all (a lane is then a coordinator: its capability prefilter skipped, a missing interpreter failing open,
    no session recorded, its questions notified). A session with only the former name (a lane started before the
    rename) is no lane to these prefilters: the exec-time guard (its shims and pre-push check) refuses there."""

    LANES = {"LOOMATIC_LANE": {"LOOMATIC_LANE": "lane-x"},
             "beside a former name": {"LOOMATIC_LANE": "lane-x", "DOTFILES_LANE": "lane-x"},
             "beside an empty former name": {"LOOMATIC_LANE": "lane-x", "DOTFILES_LANE": ""}}
    ROOTS = {"no name": {}, "empty": {"LOOMATIC_LANE": ""},
             "the former name only": {"LOOMATIC_LANE": "", "DOTFILES_LANE": "lane-x"}}

    def setUp(self) -> None:
        import harness_config
        self.hc = harness_config
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.spy_dir = self.base / "spy-bin"
        self.spy_dir.mkdir()
        self.log = self.base / "python-spy.log"
        self.spy = self.spy_dir / "python3"
        self.spy.write_text(f"#!/bin/sh\necho \"$*\" >> '{self.log}'\nexec '{sys.executable}' \"$@\"\n")
        self.spy.chmod(0o755)
        self.link(self.spy)
        install_guard(self.home / harness_config.LANE_GUARD)
        for relative in (harness_config.LANE_SESSION, harness_config.NOTIFIER):  # stubs: they only show they ran
            (self.home / relative).write_text("import sys\nsys.stdin.read()\nprint('{}')\n")
        config = self.base / "config/mux/notify.toml"
        config.parent.mkdir(parents=True)
        config.write_text("enabled = true\n")

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def link(self, target: Path) -> None:
        link = self.home / self.hc.HOOK_PYTHON
        link.parent.mkdir(parents=True, exist_ok=True)
        link.unlink(missing_ok=True)
        link.symlink_to(target)

    def run_sh(self, argv: list[str], payload: str, names: dict[str, str]) -> tuple[subprocess.CompletedProcess[str], bool]:
        """(result, whether python3 ran) of a hook command run as its harness runs it."""
        self.log.unlink(missing_ok=True)
        env = clean_env(HOME=str(self.home), XDG_CONFIG_HOME=str(self.base / "config"),
                        XDG_STATE_HOME=str(self.base / "state"), PATH=system_path(self.spy_dir), **names)
        result = subprocess.run(argv, input=payload, capture_output=True, text=True, env=env, timeout=60,
                                cwd=self.base, check=False)
        return result, self.log.exists()

    def payload(self, harness: str, command: str) -> str:
        if harness == "agy":
            return json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": command}},
                               "workspacePaths": [str(self.base)]})
        return json.dumps({"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": str(self.base),
                           "tool_input": {"command": command}})

    def test_the_lane_guard_prefilter_and_missing_interpreter_read_the_lane_name(self) -> None:
        for harness in ("claude", "codex", "agy"):
            command = ["sh", "-c", self.hc.lane_guard_command(self.home, harness)]
            payload = self.payload(harness, "gh pr merge 1")  # tier 1 only: a capability keyword, no `&`
            for label, names in {**self.LANES, **self.ROOTS}.items():
                lane = label in self.LANES
                with self.subTest(harness=harness, names=label):
                    self.link(self.spy)
                    result, ran = self.run_sh(command, payload, names)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(ran, lane, "the guard runs inside a lane only")
                    if lane:
                        body = json.loads(result.stdout)
                        decision = body["decision"] if harness == "agy" else body["hookSpecificOutput"][
                            "permissionDecision"]
                        self.assertEqual(decision, "deny")
                    else:
                        self.assertEqual(result.stdout.strip(), self.hc.AGY_PASS if harness == "agy" else "")
                    # Without the recorded interpreter: a lane fails closed, a coordinator is never locked out.
                    self.link(self.base / "missing-python")
                    result, _ = self.run_sh(command, payload, names)
                    if harness == "agy":
                        self.assertEqual(json.loads(result.stdout)["decision"], "deny" if lane else "ask")
                    else:
                        self.assertEqual(result.returncode, 2 if lane else 0, result.stderr)

    def test_the_lane_session_hook_records_in_a_lane_only(self) -> None:
        for harness in ("codex", "agy"):
            command = ["sh", "-c", self.hc.lane_session_command(self.home, harness)]
            for label, names in {**self.LANES, **self.ROOTS}.items():
                with self.subTest(harness=harness, names=label):
                    result, ran = self.run_sh(command, "{}", names)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(ran, label in self.LANES)
                    if harness == "agy":
                        self.assertEqual(result.stdout.strip(), "{}")

    def test_the_root_notifier_runs_for_a_root_session_only(self) -> None:
        import tomllib
        notify = tomllib.loads((ROOT / "codex/.codex/config.toml").read_text())["notify"]
        commands = {"claude": ["sh", "-c", self.hc.notify_command(self.home, "claude")],
                    "agy": ["sh", "-c", self.hc.notify_command(self.home, "agy")],
                    "codex": [*notify, json.dumps({"type": "agent-turn-complete"})]}
        for harness, command in commands.items():
            for label, names in {**self.LANES, **self.ROOTS}.items():
                with self.subTest(harness=harness, names=label):
                    result, ran = self.run_sh(command, "{}", names)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(ran, label in self.ROOTS, "the notifier runs in a root session only")


if __name__ == "__main__":
    unittest.main()
