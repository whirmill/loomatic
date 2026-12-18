#!/usr/bin/env python3
"""Loomatic's installer: the command line over the engine in installer/lib/loomatic_installer.

  sync.py install --yes [...]          install or refresh into $HOME (every flag of the engine's install: --components,
                                       --skip-dependency-install (configuration only), --home, --mux-backend, ...)
  sync.py preview|doctor|list ...      the engine's other commands, unchanged
  sync.py render-contracts [--write]   check (or regenerate) the rendered root contracts from contracts/
  sync.py verify [--changed [REF]] [--live]
                                       the installed-runtime probes of installer/checks (lib/loomatic_installer/verify.py);
                                       --live adds the live ones (workstation only, refused under CI)

Standard library only: it puts its own lib/ on sys.path (no uv, no virtual environment), and stops with one line on
a Python older than 3.11 (macOS's /usr/bin/python3 is 3.9).
"""
import sys

# Before any file-backed import: no command writes import caches into the checkout (the engine's modules and the
# kits' libraries it imports, where the bytecode guards of their tests would find them).
if __name__ == "__main__":
    sys.dont_write_bytecode = True

# One clear line on an old interpreter instead of a tomllib traceback.
if sys.version_info < (3, 11):
    sys.exit(f"sync: needs Python 3.11+ (tomllib), not {sys.version.split()[0]} ({sys.executable}): "
             "run it with a newer python3 (macOS: brew install python, then /opt/homebrew/bin/python3)")

import os  # noqa: E402

LIB = os.path.join(os.path.dirname(os.path.abspath(__file__)), "lib", "loomatic_installer")
if LIB not in sys.path:
    sys.path.insert(0, LIB)
# The runtime probes, which verify imports (check_claude_runtime.pinned_claude, check_rex_runtime.missing_rex_cli).
CHECKS = os.path.join(os.path.dirname(os.path.abspath(__file__)), "checks")

RENDER_CONTRACTS = "render-contracts"
VERIFY = "verify"


def main(argv: "list[str] | None" = None) -> int:
    args = sys.argv[1:] if argv is None else list(argv)
    program = os.path.basename(sys.argv[0]) if sys.argv and sys.argv[0] else "sync.py"
    if args[:1] == [RENDER_CONTRACTS]:
        import render_contracts

        sys.argv = [f"{program} {RENDER_CONTRACTS}", *args[1:]]
        return render_contracts.main()
    if args[:1] == [VERIFY]:
        if CHECKS not in sys.path:
            sys.path.append(CHECKS)
        import verify

        return verify.main(args[1:], program=f"{program} {VERIFY}")
    if args[:1] in (["-h"], ["--help"]):
        print(f"{program} {RENDER_CONTRACTS} [--write|--print HARNESS|--installed]: the root contracts; "
              f"{program} {VERIFY} [--changed [REF]] [--live]: the installed-runtime probes. The engine's commands:\n")
    import bootstrap

    sys.argv = [program, *args]
    try:
        return bootstrap.main(args)
    except bootstrap.SelectionAborted as error:
        print(str(error), file=sys.stderr)
        return 1
    except bootstrap.BootstrapError as error:
        print(f"bootstrap error: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
