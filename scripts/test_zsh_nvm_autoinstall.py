#!/usr/bin/env python3
"""Test automatic `nvm install` for missing `.nvmrc` versions on the fast zsh path (#57)."""
from __future__ import annotations

import shutil
import tempfile
import unittest
from pathlib import Path

from gate_python import system_path
from test_zsh_startup import (
    ANTIGEN_ZSH_NVM_STUB,
    corepack_calls,
    fixture,
    install_fake_node,
    nvm_log_lines,
    run_tty_session,
    run_zsh,
    write_nvm_alias,
)


FAKE_NVM_AUTOINSTALL = r"""print -r -- "source:${1:-eager}" >> "${NVM_TEST_LOG}"

nvm_find_nvmrc() {
  emulate -L zsh
  local dir="$PWD"
  while :; do
    if [[ -f "$dir/.nvmrc" ]]; then
      print -r -- "$dir/.nvmrc"
      return 0
    fi
    [[ "$dir" == "/" ]] && return 1
    dir="${dir:h}"
  done
}

_fake_nvm_resolve() {
  emulate -L zsh
  local nvm_dir="${NVM_DIR%/}" spec="${1:-}"
  local pair key val
  spec="${spec%%#*}"
  spec="${spec%$'\r'}"
  spec="${spec#"${spec%%[![:space:]]*}"}"
  spec="${spec%"${spec##*[![:space:]]}"}"
  if [[ -n "${FAKE_NVM_VERSION_MAP:-}" ]]; then
    for pair in "${(@s/:/)FAKE_NVM_VERSION_MAP}"; do
      key="${pair%%=*}"
      val="${pair#*=}"
      if [[ "$spec" == "$key" && -x "$nvm_dir/versions/node/${val}/bin/node" ]]; then
        print -r -- "$val"
        return 0
      fi
    done
  fi
  local -i depth=0
  while (( depth < 10 )) && [[ -n "$spec" && -f "$nvm_dir/alias/$spec" && -r "$nvm_dir/alias/$spec" ]]; do
    IFS= read -r spec < "$nvm_dir/alias/$spec"
    spec="${spec%%#*}"
    spec="${spec%$'\r'}"
    spec="${spec#"${spec%%[![:space:]]*}"}"
    spec="${spec%"${spec##*[![:space:]]}"}"
    (( depth++ ))
  done
  spec="${spec#v}"
  if [[ -n "$spec" && -x "$nvm_dir/versions/node/v${spec}/bin/node" ]]; then
    print -r -- "v${spec}"
    return 0
  fi
  local -a matches
  local dir
  matches=("$nvm_dir"/versions/node/v${spec}.*(N-/On))
  for dir in "${matches[@]}"; do
    if [[ -x "$dir/bin/node" ]]; then
      print -r -- "${dir:t}"
      return 0
    fi
  done
  print -r -- "N/A"
  return 3
}

_fake_nvm_apply_use() {
  emulate -L zsh
  local nvm_dir="${NVM_DIR%/}" ver="$1" bin entry
  bin="${nvm_dir}/versions/node/${ver}/bin"
  # Mirror nvm.sh's nvm_change_path: replace in place when an nvm bin precedes system bins, else prepend.
  local -a new_path
  local replaced=0 seen_sys=0
  for entry in "${path[@]}"; do
    if [[ "$entry" == (/bin|/usr/bin|/usr/local/bin) ]]; then  # gate-python: mirrors nvm_change_path check, not a PATH
      seen_sys=1
    fi
    if (( ! replaced && ! seen_sys )) && [[ "$entry" == "${nvm_dir}/versions/node/"*/bin ]]; then
      new_path+=("$bin")
      replaced=1
    else
      new_path+=("$entry")
    fi
  done
  if (( replaced )); then
    path=("${new_path[@]}")
  else
    path=("$bin" "${path[@]}")
  fi
  export PATH NVM_BIN="$bin" NVM_INC="${bin:h}/include/node"
  rehash
}

nvm() {
  emulate -L zsh
  print -r -- "nvm $*" >> "${NVM_TEST_LOG}"
  local nvm_dir="${NVM_DIR%/}" cmd="${1:-}"
  case "$cmd" in
    version)
      if (( $# < 2 )); then
        if [[ -n "${NVM_BIN:-}" && "${NVM_BIN}" == "${nvm_dir}/versions/node/"*/bin ]]; then
          print -r -- "${${NVM_BIN:h}:t}"
        else
          print -r -- "system"
        fi
        return 0
      fi
      _fake_nvm_resolve "$2"
      return $?
      ;;
    use)
      local spec="${2:-}" rc ver
      if [[ -z "$spec" ]]; then
        rc="$(nvm_find_nvmrc)" || return 1
        IFS= read -r spec < "$rc"
      fi
      ver="$(_fake_nvm_resolve "$spec")" || return $?
      _fake_nvm_apply_use "$ver"
      return 0
      ;;
    install)
      local spec="${2:-}" rc pair key val ver=""
      if [[ -z "$spec" ]]; then
        rc="$(nvm_find_nvmrc)" || return 1
        IFS= read -r spec < "$rc"
      fi
      spec="${spec%%#*}"
      spec="${spec%$'\r'}"
      spec="${spec#"${spec%%[![:space:]]*}"}"
      spec="${spec%"${spec##*[![:space:]]}"}"
      if [[ -n "${FAKE_NVM_FAIL_SPECS:-}" ]]; then
        for key in "${(@s/:/)FAKE_NVM_FAIL_SPECS}"; do
          if [[ "$key" == "*" || "$key" == "$spec" ]]; then
            print -r -- "FAKE_NVM_INSTALL_FAILED: ${spec}" >&2
            return 3
          fi
        done
      fi
      local map="${FAKE_NVM_INSTALL_MAP:-20=v20.18.0:v20.18.0=v20.18.0:18=v18.20.4:lts/jod=v22.14.0}"
      for pair in "${(@s/:/)map}"; do
        key="${pair%%=*}"
        val="${pair#*=}"
        if [[ "$spec" == "$key" ]]; then
          ver="$val"
          break
        fi
      done
      if [[ -z "$ver" ]]; then
        print -r -- "FAKE_NVM_INSTALL_FAILED: ${spec}" >&2
        return 3
      fi
      local bin_dir="${nvm_dir}/versions/node/${ver}/bin"
      command mkdir -p "$bin_dir"
      print -r -- '#!/bin/sh' >| "$bin_dir/node"
      print -r -- "echo ${ver}" >> "$bin_dir/node"
      command chmod 0755 "$bin_dir/node"
      print -r -- '#!/bin/sh' >| "$bin_dir/corepack"
      print -r -- 'printf "%s\n" "$*" >> "$HOME/corepack-calls"' >> "$bin_dir/corepack"
      print -r -- 'ln -s corepack "$3/$4"' >> "$bin_dir/corepack"
      command chmod 0755 "$bin_dir/corepack"
      if [[ "$spec" == lts/* ]]; then
        command mkdir -p "${nvm_dir}/alias/${spec:h}"
        print -r -- "$ver" >| "${nvm_dir}/alias/${spec}"
      fi
      print -r -- "Downloading and installing node ${ver}..."
      if [[ "${FAKE_NVM_INSTALL_USE:-0}" == "1" ]]; then
        _fake_nvm_apply_use "$ver"
      fi
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

if [[ "${1:-}" != "--no-use" ]]; then
  nvm use default
fi
"""

ANTIGEN_ZSH_NVM_AUTOINSTALL_STUB = r"""antigen() {
  if [[ $1 == apply ]]; then
    path=(${path:#$HOME/.local/bin})
    export PATH="$HOME/plugin/bin:$PATH"
    print -r -- "zsh-nvm-env:NVM_NO_USE=${NVM_NO_USE-unset}:NVM_AUTO_USE=${NVM_AUTO_USE-unset}:NVM_LAZY_LOAD=${NVM_LAZY_LOAD-unset}" >> "${NVM_TEST_LOG}"
    local nvm_dir="${NVM_DIR%/}"
    if [[ -f "$nvm_dir/nvm.sh" ]]; then
      if [[ "${NVM_NO_USE:-}" == true ]]; then
        source "$nvm_dir/nvm.sh" --no-use
      else
        () { source "$nvm_dir/nvm.sh"; }
      fi
      if [[ "${NVM_AUTO_USE:-}" == true ]]; then
        _zsh_nvm_auto_use() {
          typeset -f nvm_find_nvmrc >/dev/null 2>&1 || return 0
          local cur rc spec target
          cur="$(nvm version)"
          rc="$(nvm_find_nvmrc)"
          if [[ -n "$rc" ]]; then
            spec="$(<"$rc")"
            target="$(nvm version "$spec")"
            if [[ "$target" == "N/A" ]]; then
              print -r -- "zsh-nvm-auto-use:install:$spec" >> "${NVM_TEST_LOG}"
              nvm install "$spec" && nvm use "$spec" && export NVM_AUTO_USE_ACTIVE=true
            elif [[ "$target" != "$cur" ]]; then
              nvm use "$target"
              export NVM_AUTO_USE_ACTIVE=true
            fi
          elif [[ "$cur" != "$(nvm version default)" && "${NVM_AUTO_USE_ACTIVE:-}" == true ]]; then
            nvm use default
          fi
        }
        typeset -ga chpwd_functions
        (( ${chpwd_functions[(Ie)_zsh_nvm_auto_use]} )) || chpwd_functions+=(_zsh_nvm_auto_use)
        _zsh_nvm_auto_use
      fi
    fi
  fi
}
"""

STATE_FN = (
    'report() {\n'
    '  local tag="$1" n=0 p\n'
    '  for p in "${path[@]}"; do [[ "$p" == "${NVM_DIR%/}/versions/node/"*/bin ]] && (( n++ )); done\n'
    '  print -r -- "ST""|$tag|${commands[node]:-none}|${NVM_BIN-unset}|${NVM_INC-unset}|'
    '${ZSH_PROJECT_NODE_KEY-unset}|${ZSH_PROJECT_NODE_BIN-unset}|$n|${path[1]:-none}"\n'
    '}\n'
)


def parse_states(output: str) -> dict[str, list[str]]:
    return {
        parts[1]: parts[2:]
        for line in output.replace("\r", "").splitlines()
        if line.startswith("ST|")
        for parts in [line.split("|")]
    }


def autoinstall_fixture(
    home: Path,
    versions: tuple[str, ...] = ("v24.1.0", "v22.3.0"),
    aliases: dict[str, str] | None = None,
    *,
    antigen_stub: str = ANTIGEN_ZSH_NVM_STUB,
) -> tuple[dict[str, str], Path]:
    """Isolated HOME with a fake nvm.sh supporting `nvm install` (success/fail + call log)."""
    env = fixture(home)
    for name in tuple(env):
        if name.startswith((
            "NVM_",
            "ZSH_NVM_",
            "ZSH_PROJECT_NODE_",
            "REX_",
            "DIRENV_",
            "SDKMAN_",
            "ANTIGRAVITY_",
            "FAKE_NVM_",
        )):
            env.pop(name)
    env.pop("LOOMATIC_NVM_AUTO_INSTALL", None)
    nvm_dir = home / ".nvm"
    nvm_dir.mkdir(parents=True, exist_ok=True)
    (nvm_dir / "nvm.sh").write_text(FAKE_NVM_AUTOINSTALL, encoding="utf-8")
    for version in versions:
        install_fake_node(nvm_dir, version)
    for alias_name, content in (aliases if aliases is not None else {"default": "v24.1.0\n"}).items():
        write_nvm_alias(nvm_dir, alias_name, content)
    system = home / "system/bin"
    system.mkdir(parents=True, exist_ok=True)
    sys_node = system / "node"
    sys_node.write_text("#!/bin/sh\necho system-node\n", encoding="utf-8")
    sys_node.chmod(0o755)
    (home / ".antigen/antigen.zsh").write_text(antigen_stub, encoding="utf-8")
    env["PATH"] = system_path(system)
    env["NVM_DIR"] = str(nvm_dir)
    env["NVM_TEST_LOG"] = str(home / "nvm-calls.log")
    return env, nvm_dir


def assert_positive_autoinstall_control(home: Path, spec: str = "20", expected_ver: str = "v20.18.0") -> None:
    """Prove the fixture triggers auto-install in a clean interactive TTY shell before testing guards."""
    control_home = home / "control-home"
    control_home.mkdir()
    env, nvm_dir = autoinstall_fixture(control_home)
    proj = control_home / "proj"
    proj.mkdir()
    (proj / ".nvmrc").write_text(f"{spec}\n", encoding="utf-8")
    output = run_zsh(
        ["-lic", f'cd "{proj}"; print -r -- "CTL|${{commands[node]:-none}}|$(node -v)|${{NVM_BIN-unset}}"'],
        env,
        tty=True,
        cwd=control_home,
    )
    log = nvm_log_lines(control_home)
    expected_bin = f"{nvm_dir}/versions/node/{expected_ver}/bin"
    assert f"nvm install {spec}" in log, (log, output)
    lines = output.replace("\r", "").splitlines()
    assert f"CTL|{expected_bin}/node|{expected_ver}|{expected_bin}" in lines, (lines, log)


@unittest.skipUnless(shutil.which("zsh"), "zsh absent; nvm auto-install check skipped")
class ZshNvmAutoInstallTests(unittest.TestCase):
    def test_tty_missing_nvmrc_auto_installs_selects_and_reverts(self) -> None:
        """Missing `.nvmrc` in an interactive TTY shell sources nvm.sh on demand, runs `nvm install <spec>`, selects it via the fast path, and reverts on leave."""
        # 1. cd into missing `.nvmrc` project (commented spec + packageManager corepack + REX_BIN_DIR), leave, re-enter fast.
        with self.subTest(case="cd-install-select-corepack-revert"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home)
            rex_bin = home / "rex-bin"
            rex_bin.mkdir()
            env["REX_BIN_DIR"] = str(rex_bin)
            env["PATH"] = system_path(rex_bin, home / "system/bin")

            proj = home / "proj"
            (proj / "sub").mkdir(parents=True)
            (proj / ".nvmrc").write_text("# node pin\n20 # missing\n", encoding="utf-8")
            (proj / "package.json").write_text('{"name": "p", "packageManager": "pnpm@10.34.9"}\n', encoding="utf-8")

            v24 = nvm_dir / "versions/node/v24.1.0"
            v20 = nvm_dir / "versions/node/v20.18.0"
            cmd = (
                STATE_FN
                + "report start\n"
                + f'cd "{proj}"; report in_proj\n'
                + 'print -r -- "PNPM|${commands[pnpm]:-none}|$(node -v)"\n'
                + f'cd "{proj}/sub"; report in_sub\n'
                + 'cd "$HOME"; report left\n'
            )
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert [line for line in log if line.startswith("nvm install")] == ["nvm install 20"], (log, output)

            st = parse_states(output)
            assert st["start"] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node", "unset", "unset", "1", str(rex_bin)], st
            assert st["in_proj"] == [
                f"{v20}/bin/node",
                f"{v20}/bin",
                f"{v20}/include/node",
                f"{proj}/.nvmrc:20",
                f"{v20}/bin",
                "1",
                str(rex_bin),
            ], st
            assert st["in_sub"] == st["in_proj"], st
            assert st["left"] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node", "unset", "unset", "1", str(rex_bin)], st
            assert f"PNPM|{v20}/bin/pnpm|v20.18.0" in output.replace("\r", "").splitlines(), output
            assert corepack_calls(home) == [f"enable --install-directory {v20}/bin pnpm"], corepack_calls(home)

            # Now v20.18.0 is installed: a subsequent TTY shell entering proj uses the pure-zsh fast path (no nvm calls).
            output2 = run_zsh(
                ["-lic", f'cd "{proj}"; print -r -- "FAST|${{commands[node]:-none}}|$(node -v)"'],
                env,
                tty=True,
                cwd=home,
            )
            log2 = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log2), log2
            assert f"FAST|{v20}/bin/node|v20.18.0" in output2.replace("\r", "").splitlines(), output2

        # 2. Starting a TTY shell directly inside the missing `.nvmrc` project installs on startup.
        with self.subTest(case="startup-inside-project"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-start-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home)
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
            v20 = nvm_dir / "versions/node/v20.18.0"
            output = run_zsh(
                ["-lic", STATE_FN + "report start\n"],
                env,
                tty=True,
                cwd=proj,
            )
            log = nvm_log_lines(home)
            assert [line for line in log if line.startswith("nvm install")] == ["nvm install 20"], (log, output)
            st = parse_states(output)
            assert st["start"][:3] == [f"{v20}/bin/node", f"{v20}/bin", f"{v20}/include/node"], st
            assert st["start"][4:6] == [f"{v20}/bin", "1"], st

        # 3. On-demand nvm.sh sourcing when Antigen/zsh-nvm did NOT load nvm.sh at startup.
        with self.subTest(case="on-demand-nvm-source"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-ondemand-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home, antigen_stub="")
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
            v24 = nvm_dir / "versions/node/v24.1.0"
            v20 = nvm_dir / "versions/node/v20.18.0"

            # In $HOME, nvm.sh is never sourced when default resolves in zsh.
            run_zsh(["-lic", "true"], env, tty=True, cwd=home)
            assert nvm_log_lines(home) == []

            # Entering a missing `.nvmrc` project sources nvm.sh on demand, installs 20, selects it, and reverts on leave.
            cmd = STATE_FN + f'cd "{proj}"; report in_proj; cd "$HOME"; report left\n'
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert "source:--no-use" in log and "source:eager" not in log, log
            assert [line for line in log if line.startswith("nvm install")] == ["nvm install 20"], (log, output)
            st = parse_states(output)
            assert st["in_proj"][:3] == [f"{v20}/bin/node", f"{v20}/bin", f"{v20}/include/node"], st
            assert st["in_proj"][4:6] == [f"{v20}/bin", "1"], st
            assert st["left"][:3] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node"], st

        # 4. Real-nvm-like `nvm install` that also mutates PATH/NVM_BIN still deduplicates PATH, preserves REX_BIN_DIR and reverts.
        with self.subTest(case="install-also-mutates-path"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-use-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home)
            rex_bin = home / "rex-bin"
            rex_bin.mkdir()
            env["REX_BIN_DIR"] = str(rex_bin)
            env["PATH"] = system_path(rex_bin, home / "system/bin")
            env["FAKE_NVM_INSTALL_USE"] = "1"
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
            v24 = nvm_dir / "versions/node/v24.1.0"
            v20 = nvm_dir / "versions/node/v20.18.0"
            cmd = STATE_FN + f'cd "{proj}"; report in_proj; cd "$HOME"; report left\n'
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert [line for line in log if line.startswith("nvm install")] == ["nvm install 20"], (log, output)
            st = parse_states(output)
            assert st["in_proj"] == [
                f"{v20}/bin/node",
                f"{v20}/bin",
                f"{v20}/include/node",
                f"{proj}/.nvmrc:20",
                f"{v20}/bin",
                "1",
                str(rex_bin),
            ], st
            assert st["left"] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node", "unset", "unset", "1", str(rex_bin)], st

        # 5. Missing LTS alias in `.nvmrc` (`lts/jod`) installs and selects cleanly.
        with self.subTest(case="missing-lts-alias"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-lts-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home)
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("lts/jod\n", encoding="utf-8")
            v24 = nvm_dir / "versions/node/v24.1.0"
            v22_14 = nvm_dir / "versions/node/v22.14.0"
            cmd = STATE_FN + f'cd "{proj}"; report in_proj; cd "$HOME"; report left\n'
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert [line for line in log if line.startswith("nvm install")] == ["nvm install lts/jod"], (log, output)
            st = parse_states(output)
            assert st["in_proj"][:3] == [f"{v22_14}/bin/node", f"{v22_14}/bin", f"{v22_14}/include/node"], st
            assert st["left"][:3] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node"], st

    def test_nvm_fallback_hit_and_system_nvmrc_skip_install(self) -> None:
        """When the pure-zsh resolver or `nvm version` fallback already finds the version (or `.nvmrc` is `system`), `nvm install` is never called."""
        with tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-skip-") as raw:
            root = Path(raw).resolve()
            assert_positive_autoinstall_control(root)

            home = root / "work-home"
            home.mkdir()
            env, nvm_dir = autoinstall_fixture(home)
            v22 = nvm_dir / "versions/node/v22.3.0"
            v24 = nvm_dir / "versions/node/v24.1.0"

            # A. zsh resolver misses `custom-nvm-only`, but `nvm version` fallback resolves it to installed v22.3.0 -> no install.
            fallback_proj = home / "fallback-proj"
            fallback_proj.mkdir()
            (fallback_proj / ".nvmrc").write_text("custom-nvm-only\n", encoding="utf-8")
            output = run_zsh(
                ["-lic", f'cd "{fallback_proj}"; print -r -- "FB|${{commands[node]:-none}}|$(node -v)"'],
                {**env, "FAKE_NVM_VERSION_MAP": "custom-nvm-only=v22.3.0"},
                tty=True,
                cwd=home,
            )
            log = nvm_log_lines(home)
            assert "nvm version custom-nvm-only" in log, log
            assert not any(line.startswith("nvm install") for line in log), log
            assert f"FB|{v22}/bin/node|v22.3.0" in output.replace("\r", "").splitlines(), output

            # B. `.nvmrc` containing `system` never triggers `nvm install` or `nvm version`.
            sys_proj = home / "sys-proj"
            sys_proj.mkdir()
            (sys_proj / ".nvmrc").write_text("system\n", encoding="utf-8")
            output = run_zsh(
                ["-lic", f'cd "{sys_proj}"; print -r -- "SYS|${{commands[node]:-none}}"'],
                env,
                tty=True,
                cwd=home,
            )
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log
            assert f"SYS|{v24}/bin/node" in output.replace("\r", "").splitlines(), output

            # C. Already-installed `.nvmrc` (`22`) stays pure zsh: neither `nvm version` nor `nvm install`.
            inst_proj = home / "inst-proj"
            inst_proj.mkdir()
            (inst_proj / ".nvmrc").write_text("22\n", encoding="utf-8")
            output = run_zsh(
                ["-lic", f'cd "{inst_proj}"; print -r -- "INST|${{commands[node]:-none}}|$(node -v)"'],
                env,
                tty=True,
                cwd=home,
            )
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log
            assert f"INST|{v22}/bin/node|v22.3.0" in output.replace("\r", "").splitlines(), output

    def test_non_tty_agent_and_lane_shells_never_auto_install(self) -> None:
        """Non-TTY shells, agent shells (CLAUDECODE, CODEX_THREAD_ID, ANTIGRAVITY_*) and lane shells (LOOMATIC_LANE, LOOMATIC_LANE_SHIMS) never run `nvm install`."""
        with tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-guards-") as raw:
            root = Path(raw).resolve()
            assert_positive_autoinstall_control(root)

            home = root / "work-home"
            home.mkdir()
            env, nvm_dir = autoinstall_fixture(home)
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
            v20_dir = nvm_dir / "versions/node/v20.18.0"
            v24 = nvm_dir / "versions/node/v24.1.0"

            # 1. Non-TTY shells: -lc, -ic, -lic without PTY, and PTY with TERM=dumb (ZSH_HAS_TTY=0).
            non_tty_cases = (
                ("lc-cd", ["-lc", f'cd "{proj}"; print -r -- "N|${{commands[node]:-none}}"'], env, False, home),
                ("lc-cwd", ["-lc", 'print -r -- "N|${commands[node]:-none}"'], env, False, proj),
                ("ic-no-tty", ["-ic", f'cd "{proj}"; print -r -- "N|${{commands[node]:-none}}"'], env, False, home),
                ("lic-no-tty", ["-lic", f'cd "{proj}"; print -r -- "N|${{commands[node]:-none}}"'], env, False, home),
                ("tty-dumb", ["-lic", f'cd "{proj}"; print -r -- "N|${{commands[node]:-none}}"'], {**env, "TERM": "dumb"}, True, home),
            )
            for label, args, case_env, use_tty, cwd in non_tty_cases:
                with self.subTest(non_tty=label):
                    output = run_zsh(args, case_env, tty=use_tty, cwd=cwd)
                    log = nvm_log_lines(home)
                    assert not any(line.startswith("nvm install") for line in log), (label, log, output)
                    assert not v20_dir.exists(), (label, v20_dir)

            # 2. Agent and lane markers in a real interactive TTY shell (ZSH_HAS_TTY=1): still never install.
            shims = home / "lane-shims"
            shims.mkdir()
            (shims / "lane-shim.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            marker_cases = (
                ("CLAUDECODE", {"CLAUDECODE": "1"}),
                ("CODEX_THREAD_ID", {"CODEX_THREAD_ID": "thread-test"}),
                ("ANTIGRAVITY_AGENT", {"ANTIGRAVITY_AGENT": "1"}),
                ("ANTIGRAVITY_CONVERSATION_ID", {"ANTIGRAVITY_CONVERSATION_ID": "conv-test"}),
                ("LOOMATIC_LANE", {"LOOMATIC_LANE": "1"}),
                ("LOOMATIC_LANE_SHIMS", {"LOOMATIC_LANE_SHIMS": str(shims), "PATH": system_path(shims, home / "system/bin")}),
            )
            for label, extra in marker_cases:
                with self.subTest(marker=label):
                    case_env = {**env, **extra}
                    output = run_zsh(
                        ["-lic", f'cd "{proj}"; print -r -- "M|${{ZSH_HAS_TTY:-0}}|${{commands[node]:-none}}|${{path[1]:-none}}"'],
                        case_env,
                        tty=True,
                        cwd=home,
                    )
                    log = nvm_log_lines(home)
                    assert not any(line.startswith("nvm install") for line in log), (label, log, output)
                    assert not v20_dir.exists(), (label, v20_dir)
                    lines = output.replace("\r", "").splitlines()
                    m_line = next(line for line in lines if line.startswith("M|"))
                    _, has_tty, node_cmd, first_path = m_line.split("|")
                    assert has_tty == "1", (label, m_line)
                    assert node_cmd == f"{v24}/bin/node", (label, m_line)
                    if label == "LOOMATIC_LANE_SHIMS":
                        assert first_path == str(shims), (label, m_line)

    def test_engines_node_never_triggers_auto_install(self) -> None:
        """Auto-install is `.nvmrc` only: `engines.node` in `package.json` never runs `nvm install`."""
        with tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-engines-") as raw:
            root = Path(raw).resolve()
            assert_positive_autoinstall_control(root)

            home = root / "work-home"
            home.mkdir()
            env, nvm_dir = autoinstall_fixture(home)
            v24 = nvm_dir / "versions/node/v24.1.0"

            for dirname, expr in (("eng-x", "20.x"), ("eng-exact", "20"), ("eng-caret", "^18.0.0")):
                proj = home / dirname
                proj.mkdir()
                (proj / "package.json").write_text(f'{{"engines": {{"node": "{expr}"}}}}\n', encoding="utf-8")

            cmd = (
                STATE_FN
                + "report start\n"
                + f'cd "{home}/eng-x"; report eng_x\n'
                + f'cd "{home}/eng-exact"; report eng_exact\n'
                + f'cd "{home}/eng-caret"; report eng_caret\n'
            )
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm install") for line in log), (log, output)
            assert not (nvm_dir / "versions/node/v20.18.0").exists()
            assert not (nvm_dir / "versions/node/v18.20.4").exists()
            st = parse_states(output)
            for tag in ("start", "eng_x", "eng_exact", "eng_caret"):
                assert st[tag][:3] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node"], (tag, st)

            # Starting directly inside an `engines.node` project also never triggers `nvm install`.
            output2 = run_zsh(["-lic", STATE_FN + "report start\n"], env, tty=True, cwd=home / "eng-x")
            log2 = nvm_log_lines(home)
            assert not any(line.startswith("nvm install") for line in log2), (log2, output2)
            assert not (nvm_dir / "versions/node/v20.18.0").exists()

    def test_opt_out_and_nvm_auto_use_opt_back(self) -> None:
        """`LOOMATIC_NVM_AUTO_INSTALL=0` disables auto-install (default on); `NVM_AUTO_USE=true` hands `.nvmrc` back to zsh-nvm."""
        with tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-opts-") as raw:
            root = Path(raw).resolve()
            # 1. Default (unset) and explicit LOOMATIC_NVM_AUTO_INSTALL=1 both auto-install.
            assert_positive_autoinstall_control(root)
            with self.subTest(case="explicit-enabled"):
                home = root / "enabled-home"
                home.mkdir()
                env, nvm_dir = autoinstall_fixture(home)
                proj = home / "proj"
                proj.mkdir()
                (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
                output = run_zsh(
                    ["-lic", f'cd "{proj}"; print -r -- "ON|${{commands[node]:-none}}|$(node -v)"'],
                    {**env, "LOOMATIC_NVM_AUTO_INSTALL": "1"},
                    tty=True,
                    cwd=home,
                )
                log = nvm_log_lines(home)
                v20 = nvm_dir / "versions/node/v20.18.0"
                assert "nvm install 20" in log, log
                assert f"ON|{v20}/bin/node|v20.18.0" in output.replace("\r", "").splitlines(), output

            # 2. Opt-out LOOMATIC_NVM_AUTO_INSTALL=0 disables auto-install on cd and on startup in project.
            with self.subTest(case="opt-out-zero"):
                home = root / "optout-home"
                home.mkdir()
                env, nvm_dir = autoinstall_fixture(home)
                proj = home / "proj"
                proj.mkdir()
                (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
                v24 = nvm_dir / "versions/node/v24.1.0"
                optout_env = {**env, "LOOMATIC_NVM_AUTO_INSTALL": "0"}

                output = run_zsh(
                    ["-lic", f'cd "{proj}"; print -r -- "OFF|${{commands[node]:-none}}|${{NVM_BIN-unset}}"'],
                    optout_env,
                    tty=True,
                    cwd=home,
                )
                log = nvm_log_lines(home)
                assert not any(line.startswith("nvm install") for line in log), (log, output)
                assert not (nvm_dir / "versions/node/v20.18.0").exists()
                assert f"OFF|{v24}/bin/node|{v24}/bin" in output.replace("\r", "").splitlines(), output

                output2 = run_zsh(["-lic", 'print -r -- "OFF2|${commands[node]:-none}"'], optout_env, tty=True, cwd=proj)
                log2 = nvm_log_lines(home)
                assert not any(line.startswith("nvm install") for line in log2), (log2, output2)
                assert not (nvm_dir / "versions/node/v20.18.0").exists()

            # 3. Opt-back NVM_AUTO_USE=true: zsh_project_node defers `.nvmrc` to zsh-nvm's `_zsh_nvm_auto_use`.
            with self.subTest(case="nvm-auto-use-defers-no-install-stub"):
                home = root / "autouse-defer-home"
                home.mkdir()
                env, nvm_dir = autoinstall_fixture(home, antigen_stub=ANTIGEN_ZSH_NVM_STUB)
                proj = home / "proj"
                proj.mkdir()
                (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
                run_zsh(["-lic", f'cd "{proj}"'], {**env, "NVM_AUTO_USE": "true"}, tty=True, cwd=home)
                log = nvm_log_lines(home)
                assert "zsh-nvm-env:NVM_NO_USE=true:NVM_AUTO_USE=true:NVM_LAZY_LOAD=unset" in log, log
                assert not any(line.startswith("nvm install") for line in log), log
                assert not (nvm_dir / "versions/node/v20.18.0").exists()

            with self.subTest(case="nvm-auto-use-owns-install"):
                home = root / "autouse-install-home"
                home.mkdir()
                env, nvm_dir = autoinstall_fixture(home, antigen_stub=ANTIGEN_ZSH_NVM_AUTOINSTALL_STUB)
                proj = home / "proj"
                proj.mkdir()
                (proj / ".nvmrc").write_text("20\n", encoding="utf-8")
                v20 = nvm_dir / "versions/node/v20.18.0"
                output = run_zsh(
                    [
                        "-lic",
                        f'cd "{proj}"; print -r -- "AU|${{commands[node]:-none}}|${{NVM_AUTO_USE_ACTIVE-unset}}|'
                        '${ZSH_PROJECT_NODE_KEY-unset}|${ZSH_PROJECT_NODE_BIN-unset}"',
                    ],
                    {**env, "NVM_AUTO_USE": "true"},
                    tty=True,
                    cwd=home,
                )
                log = nvm_log_lines(home)
                assert "zsh-nvm-auto-use:install:20" in log, log
                assert [line for line in log if line.startswith("nvm install")] == ["nvm install 20"], log
                assert f"AU|{v20}/bin/node|true|unset|unset" in output.replace("\r", "").splitlines(), output

    def test_failed_install_preserves_path_prints_once_and_does_not_retry_in_shell(self) -> None:
        """A failed or offline install leaves PATH unchanged, prints nvm's message once, and is not retried on later prompts or re-entry in that shell."""
        # 1. Interactive TTY session (real prompts + cd sub + cd $HOME + cd back): fails once, preserves PATH, still installs another project.
        with self.subTest(case="tty-session-fail-once-no-retry"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-fail-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home)
            env["FAKE_NVM_FAIL_SPECS"] = "99"
            fail_proj = home / "fail-proj"
            (fail_proj / "sub").mkdir(parents=True)
            (fail_proj / ".nvmrc").write_text("99\n", encoding="utf-8")
            good_proj = home / "good-proj"
            good_proj.mkdir()
            (good_proj / ".nvmrc").write_text("20\n", encoding="utf-8")
            v24 = nvm_dir / "versions/node/v24.1.0"
            v20 = nvm_dir / "versions/node/v20.18.0"

            snap = (
                'snap() { print -r -- "SNAP""|$1|$PATH|${commands[node]:-none}|${NVM_BIN-unset}|${NVM_INC-unset}|'
                '${ZSH_PROJECT_NODE_KEY-unset}|${ZSH_PROJECT_NODE_BIN-unset}"; }'
            )
            output = run_tty_session(
                env,
                home,
                [
                    snap,
                    "snap before",
                    f'cd "{fail_proj}"',
                    "snap after_fail1",
                    "",
                    "true",
                    f'cd "{fail_proj}/sub"',
                    "",
                    f'cd "{fail_proj}"',
                    'cd "$HOME"',
                    "",
                    f'cd "{fail_proj}"',
                    "snap after_reenter",
                    f'cd "{good_proj}"',
                    "snap after_good",
                ],
            )
            log = nvm_log_lines(home)
            assert [line for line in log if line == "nvm install 99"] == ["nvm install 99"], (log, output)
            assert [line for line in log if line == "nvm install 20"] == ["nvm install 20"], (log, output)
            assert output.count("FAKE_NVM_INSTALL_FAILED: 99") == 1, output

            snaps = {
                parts[1]: parts[2:]
                for line in output.splitlines()
                if line.startswith("SNAP|")
                for parts in [line.split("|")]
            }
            assert snaps["before"][1:] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node", "unset", "unset"], snaps
            assert snaps["after_fail1"] == snaps["before"], snaps
            assert snaps["after_reenter"] == snaps["before"], snaps
            assert snaps["after_good"][1:4] == [f"{v20}/bin/node", f"{v20}/bin", f"{v20}/include/node"], snaps

            # 2. A fresh TTY shell once back online retries and succeeds (failure cache is per-shell, not persisted).
            online_env = {**env, "FAKE_NVM_FAIL_SPECS": "", "FAKE_NVM_INSTALL_MAP": "99=v99.0.0:20=v20.18.0"}
            output_online = run_zsh(
                ["-lic", f'cd "{fail_proj}"; print -r -- "ONLINE|${{commands[node]:-none}}|$(node -v)"'],
                online_env,
                tty=True,
                cwd=home,
            )
            log_online = nvm_log_lines(home)
            v99 = nvm_dir / "versions/node/v99.0.0"
            assert [line for line in log_online if line == "nvm install 99"] == ["nvm install 99"], (log_online, output_online)
            assert f"ONLINE|{v99}/bin/node|v99.0.0" in output_online.replace("\r", "").splitlines(), output_online

        # 3. Starting directly inside the failing project: fails once at startup, not retried on prompts or re-entry.
        with self.subTest(case="startup-in-failing-project"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-failstart-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home)
            env["FAKE_NVM_FAIL_SPECS"] = "99"
            fail_proj = home / "fail-proj"
            fail_proj.mkdir()
            (fail_proj / ".nvmrc").write_text("99\n", encoding="utf-8")
            v24 = nvm_dir / "versions/node/v24.1.0"
            output = run_tty_session(
                env,
                fail_proj,
                [
                    "",
                    'cd "$HOME"',
                    f'cd "{fail_proj}"',
                    'print -r -- "FINAL""|${commands[node]:-none}|${NVM_BIN-unset}"',
                ],
            )
            log = nvm_log_lines(home)
            assert [line for line in log if line == "nvm install 99"] == ["nvm install 99"], (log, output)
            assert output.count("FAKE_NVM_INSTALL_FAILED: 99") == 1, output
            assert f"FINAL|{v24}/bin/node|{v24}/bin" in output.splitlines(), output

        # 4. Failed install when default is `system` (no nvm Node on PATH) leaves PATH unchanged with no nvm bin added.
        with self.subTest(case="fail-with-system-default"), tempfile.TemporaryDirectory(prefix="zsh-nvm-ai-failsys-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = autoinstall_fixture(home, versions=(), aliases={"default": "system\n"})
            env["FAKE_NVM_FAIL_SPECS"] = "99"
            fail_proj = home / "fail-proj"
            fail_proj.mkdir()
            (fail_proj / ".nvmrc").write_text("99\n", encoding="utf-8")
            snap = 'snap() { print -r -- "SNAP""|$1|$PATH|${commands[node]:-none}|${NVM_BIN-unset}|${NVM_INC-unset}"; }'
            output = run_tty_session(
                env,
                home,
                [
                    snap,
                    "snap before",
                    f'cd "{fail_proj}"',
                    "snap after_fail",
                    'cd "$HOME"',
                    f'cd "{fail_proj}"',
                    "snap after_reenter",
                ],
            )
            log = nvm_log_lines(home)
            assert [line for line in log if line == "nvm install 99"] == ["nvm install 99"], (log, output)
            assert output.count("FAKE_NVM_INSTALL_FAILED: 99") == 1, output
            snaps = {
                parts[1]: parts[2:]
                for line in output.splitlines()
                if line.startswith("SNAP|")
                for parts in [line.split("|")]
            }
            assert str(nvm_dir) not in snaps["before"][0] and snaps["before"][2:] == ["unset", "unset"], snaps
            assert snaps["after_fail"] == snaps["before"], snaps
            assert snaps["after_reenter"] == snaps["before"], snaps


if __name__ == "__main__":
    unittest.main()
