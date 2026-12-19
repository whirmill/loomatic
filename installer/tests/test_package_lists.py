#!/usr/bin/env python3
"""The package lists (#171, stage 8a) and the steps of an explicit install that read them.

The table below is the one manifest and package-list check: each 8a pull request moves its inventory rows
(docs/package-sources.md, "Package sources") into it, and it holds the manifest's `packages`, installer/Brewfile and
Brewfile.optional, linux-packages.txt, mise.toml with mise.lock, and uv-tools.toml to exactly those rows. The steps run
against fake brew, mise, uv, pacman and sudo first on PATH, each recording its calls; homes and every MISE_* directory
are temporary, so the real ~/.local/share/mise is never touched.
"""
from __future__ import annotations

import contextlib
import importlib
import io
import json
import os
import re
import shlex
import shutil
import subprocess
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import ModuleType
from contextlib import redirect_stdout
from typing import Any
from unittest import mock
from unittest.mock import patch

import bootstrap
from bootstrap import PENDING_EXIT, BootstrapApp, BootstrapError, load_manifest
from bootstrap_app.overlay import OVERLAY_MANIFEST, SelectionCatalog, load_overlay
from bootstrap_app.packages import FORMER_SYSTEM_KEYS
from bootstrap_manifest import validate_manifest
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform
from gate_python import python_dir
from loomatic_paths import shim_header
from runner import Runner
from fixture_tree import FAKE_PINNED_GO, fixture_repo

ROOT = fixture_repo()  # never the checkout's trees (#228)
INSTALLER = ROOT / "installer"
CUTOFF = "2026-12-01T00:00:00Z"
# Inventory rows moved so far: component -> its entries per list (row numbers of docs/bootstrap.md's inventory).
NVIM_MISE = ["npm:vscode-langservers-extracted", "npm:typescript", "npm:typescript-language-server", "npm:basedpyright",
             "npm:bash-language-server", "npm:dockerfile-language-server-nodejs",
             "npm:@microsoft/compose-language-service", "npm:yaml-language-server", "github:tamasfe/taplo",
             "github:JohnnyMorganz/StyLua"]  # rows 48, 49, 52-58
LSP_EXTRA_MISE = ["go:golang.org/x/tools/gopls", "aqua:hashicorp/terraform-ls",
                  "github:supabase-community/postgres-language-server", "npm:@tailwindcss/language-server"]  # 59-61, 63
MISE_ENTRY = {"brew": ["mise"], "distro": ["mise"]}  # mise itself: the Brewfile on macOS, the distro on Linux
# Node (row 37: nvm retired for mise's node, F7), which every npm: key runs on and mise installs first.
NODE = "node"
PI_KEY, PLAYWRIGHT_KEY = "npm:@earendil-works/pi-coding-agent", "npm:@playwright/cli"  # rows 18 and 19
# uv for a component's uv-tools.toml entries (row 65): mise on macOS and Linux (#249), mise from the Brewfile or the distro.
UV_ENTRY = {"brew": ["mise"], "mise": ["aqua:astral-sh/uv"], "distro": ["mise"]}
# The agent toolbelt (rows 29, 30, 32, 33, 39, 65-70 and 74): every tool a mise key on both platforms (#249), coreutils
# (row 34, timeout) from the Brewfile or the distro.
TOOLBELT_MISE = ["aqua:astral-sh/uv", "aqua:mikefarah/yq", "github:ast-grep/ast-grep", "aqua:gitlab.com/gitlab-org/cli",
                 "aqua:koalaman/shellcheck", "aqua:mvdan/sh", "aqua:rhysd/actionlint", "aqua:BurntSushi/ripgrep",
                 "aqua:sharkdp/fd", "aqua:junegunn/fzf", "aqua:jqlang/jq", "aqua:cli/cli"]
# The editor's tools from mise (#249): rows 23, 24, 43, 50 and 47 (Neovim, the tree-sitter CLI, lazygit,
# lua-language-server, marksman), then ripgrep and fd.
EDITOR_MISE = ["aqua:neovim/neovim", "aqua:tree-sitter/tree-sitter", "aqua:jesseduffield/lazygit",
               "aqua:LuaLS/lua-language-server", "aqua:artempyanykh/marksman", "aqua:BurntSushi/ripgrep", "aqua:sharkdp/fd"]
# Worktrunk (row 64): mise's aqua backend named explicitly (the registry's first backend is packslip:), with the worktrunk
# component and every harness.
WORKTRUNK = "aqua:max-sixty/worktrunk"
# antidote (#262): the v2.4.0 tag's source archive from GitHub (commit db7fc72f, the access-only checkout's pin), the
# same file on every platform.
ANTIDOTE_KEY = "http:antidote"
ANTIDOTE_URL = "https://github.com/mattmc3/antidote/archive/refs/tags/v2.4.0.tar.gz"
ANTIDOTE_SHA256 = "sha256:c35f87c063211ffb4b39de4f152b7846e3df6335aa8f4fe6edd19ea0dae3046b"
PACKAGES = {
    "posting": {"uv": ["posting"], **UV_ENTRY},  # row 6
    "lazydocker": {"mise": ["aqua:jesseduffield/lazydocker"], **MISE_ENTRY},  # row 7
    "harlequin": {"uv": ["harlequin"], **UV_ENTRY},  # row 9
    # rows 10-16; row 17 (az-log-analytics) is a manual step (docs/package-sources.md, "az-log-analytics")
    "kubernetes-azure": {"mise": ["aqua:kubernetes/kubernetes/kubectl", "aqua:helm/helm", "aqua:Azure/kubelogin",
                                  "aqua:derailed/k9s", "aqua:stern/stern", "aqua:argoproj/argo-cd",
                                  "aqua:astral-sh/uv"],
                         "uv": ["azure-cli"], "brew": ["mise"], "distro": ["mise"]},
    # The editor toolchain, rows 22-28 (row 25, the C compiler: base-devel on Linux, a manual step on macOS): make,
    # unzip, tar and curl from Brewfile.optional and the distro; Neovim, the tree-sitter CLI, lazygit (the toolkit's
    # too), lua-language-server, marksman, ripgrep, fd and uv from mise (#249) with the language servers; row 71 (ruff)
    # from uv.
    "nvim": {"brew": ["make", "unzip", "gnu-tar", "curl", "mise"],
             "distro": ["base-devel", "make", "unzip", "tar", "curl", "mise"],
             "mise": [NODE, *EDITOR_MISE, *NVIM_MISE, "aqua:astral-sh/uv"], "uv": ["ruff"]},
    # gopls builds with the pinned go (the Go port, #303), which mise installs first.
    "lsp-extra": {"brew": ["mise"], "distro": ["mise"], "mise": [NODE, "go", *LSP_EXTRA_MISE]},
    # The optional toolkit: rows 35, 45 and 46 (watch, tree, pv) from Brewfile.optional and the distro, rows 31, 36, 43
    # (lazygit, nvim's too) and 72 (gitleaks) from mise, row 44 glances (btop's replacement, a standalone tool, #249)
    # from uv; then the opt-in tools: rows 8 (dive) and 75-82 (82: 1password-cli, from 1Password's archives by mise);
    # row 62 (tfswitch) retired (#255): Terraform comes from a project's mise files.
    "toolkit": {"brew": ["mise", "watch", "tree", "pv"], "distro": ["mise", "procps-ng", "tree", "pv"],
                "mise": ["aqua:gitleaks/gitleaks", "aqua:sharkdp/bat", "aqua:direnv/direnv", "aqua:jesseduffield/lazygit",
                         "aqua:astral-sh/uv"], "uv": ["glances"]},
    "dive": {"mise": ["aqua:wagoodman/dive"], **MISE_ENTRY},
    "pandoc": {"mise": ["github:jgm/pandoc"], **MISE_ENTRY},
    "act": {"mise": ["aqua:nektos/act"], **MISE_ENTRY},
    "psql": {"brew": ["libpq"], "distro": ["postgresql-libs"]},
    "redis-cli": {"brew": ["redis"], "distro": ["valkey"]},
    "hadolint": {"mise": ["aqua:hadolint/hadolint"], **MISE_ENTRY},
    "ty": {"uv": ["ty"], **UV_ENTRY},
    "bash": {"brew": ["bash"]},
    "1password-cli": {"mise": ["http:1password-cli"], **MISE_ENTRY},
    # The harness CLIs, rows 1, 4, 5 and 18: default components' CLIs from mise (Pi on mise's node).
    "codex": {"mise": ["aqua:openai/codex", WORKTRUNK], **MISE_ENTRY},
    "pi": {"mise": [NODE, PI_KEY, WORKTRUNK], **MISE_ENTRY},
    # Row 19: the Playwright CLI on mise's node, with the opt-in browser-debug component.
    "browser-debug": {"mise": [NODE, PLAYWRIGHT_KEY], **MISE_ENTRY},
    "claude": {"mise": ["aqua:anthropics/claude-code", WORKTRUNK], **MISE_ENTRY},
    "antigravity": {"mise": ["http:antigravity-cli", WORKTRUNK], **MISE_ENTRY},
    "worktrunk": {"mise": [WORKTRUNK], **MISE_ENTRY},
    # Rows 20 and 21: git and zsh, unpinned, from the Brewfile and the distro with the default git and zsh components;
    # row 38, antidote, from mise with the zsh component (#262; the access-only profile's pinned checkout otherwise).
    "git": {"brew": ["git"], "distro": ["git"]},
    "zsh": {"brew": ["zsh", "mise"], "distro": ["zsh", "mise"], "mise": [ANTIDOTE_KEY]},
    # The Rex and Herdr binaries: row 40 (the Herdr TUI, the herdr backend component), row 42 (the Rex Linux server, the
    # rex backend component; its http:rex key is Linux-only) and row 2 (the Herdr app cask); row 3 (herdr-core on
    # Linux) is a manual step (F3, docs/package-sources.md "Bootstrap order"); row 41, the Rex.app cask rex-app, from the
    # Brewfile with the same rex component (macOS).
    "herdr": {"mise": ["github:herdrdev/herdr"], **MISE_ENTRY},
    "rex": {"brew": ["rex-app"], "mise": ["http:rex"], "distro": ["mise"]},
    "herdr-app": {"brew": ["herdr-app"]},
    # The agent toolbelt every harness implies: rows 65-70 and 74 (agent-shell), 29, 30, 32, 33 and 39 (agent-search),
    # all from mise (#249), 34 and 73 (agent-checks: coreutils brings timeout, yamllint from uv). Row 83 (semgrep) from
    # uv with the opt-in semgrep component. And the pinned Go the installer builds Loomatic's Go commands with (#303).
    "agent-shell": {"brew": ["mise", "coreutils"], "distro": ["mise", "coreutils"], "mise": ["go", *TOOLBELT_MISE],
                    "uv": ["yamllint"]},
    "semgrep": {"uv": ["semgrep"], **UV_ENTRY},
}
# The agent toolbelt's distro check on Linux (mise on PATH satisfies its entry).
TOOLBELT_PACMAN = "pacman -T coreutils"
YAMLLINT = "uv tool install --no-progress --python 3.13 --exclude-newer 2026-01-14T00:00:00Z yamllint==1.38.0"
# The components a harness selection brings with it (`implies`): its toolbelt.
IMPLIES = {name: ["agent-shell"] for name in ("pi", "claude", "codex", "antigravity")}
# The lists' entries, exactly.
BREW = {"installer/Brewfile": ['brew "mise"', 'brew "coreutils"', 'brew "git"', 'brew "zsh"', 'cask "rex-app"'],
        "installer/Brewfile.optional": ['brew "bash"', 'brew "curl"', 'brew "gnu-tar"', 'brew "libpq"', 'brew "make"',
                                        'brew "pv"', 'brew "redis"', 'brew "tree"', 'brew "unzip"', 'brew "watch"',
                                        'cask "herdr-app"']}
DISTRO = ["mise", "base-devel", "coreutils", "curl", "git", "make", "postgresql-libs", "procps-ng", "pv", "tar", "tree",
          "unzip", "valkey", "zsh"]


# 1Password's download host for the CLI (its docs' and the Homebrew cask's), at op 2.43.0.
OP_URL = "https://cache.agilebits.com/dist/1P/op2/pkg/v2.43.0/"
# The stable build of rex 1.0.1, addressed by its release commit.
REX_URL = "https://blob.superlogical.com/download/rex/stable/fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0/{asset}"


def npm(version: str, cutoff: str) -> dict[str, str]:
    """An npm: key: its exact version and, as minimum_release_age, the former npm --before cutoff (F6)."""
    return {"version": version, "minimum_release_age": cutoff}


MISE = {
    "node": "24.24.0",  # core:node, nodejs.org's archives
    "go": "1.27.5",  # core:go, go.dev's archives: the installer's build toolchain (agent-shell and lsp-extra name it)
    PI_KEY: npm("1.9.1", "2026-12-11T00:00:00Z"),
    PLAYWRIGHT_KEY: npm("0.1.25", "2026-11-19T00:00:00Z"),
    "aqua:gitleaks/gitleaks": "8.30.1",
    "aqua:hadolint/hadolint": "2.16.1",
    "aqua:jesseduffield/lazydocker": "0.25.2",
    "aqua:nektos/act": "0.2.99",
    "aqua:wagoodman/dive": "0.13.1",
    "aqua:kubernetes/kubernetes/kubectl": "1.37.4",
    "aqua:helm/helm": "4.3.3",
    "aqua:Azure/kubelogin": "0.2.22",
    "aqua:derailed/k9s": "0.60.0",
    "aqua:stern/stern": "1.35.0",
    "aqua:argoproj/argo-cd": "3.6.6",
    "aqua:anthropics/claude-code": "2.1.341",
    "aqua:openai/codex": "0.177.1",
    "aqua:max-sixty/worktrunk": "0.84.0",
    "github:herdrdev/herdr": "0.9.5",
    # The agent toolbelt on both platforms (#249); ast-grep without its sg alias, which would shadow /usr/bin/sg (F10).
    "aqua:astral-sh/uv": "0.13.9",
    "aqua:mikefarah/yq": "4.54.3",
    "github:ast-grep/ast-grep": {"version": "0.51.3", "filter_bins": ["ast-grep"]},
    "aqua:gitlab.com/gitlab-org/cli": "1.131.0",
    "aqua:koalaman/shellcheck": "0.11.0",
    "aqua:mvdan/sh": "3.14.1",
    "aqua:rhysd/actionlint": "1.7.12",
    "aqua:BurntSushi/ripgrep": "16.0.0",
    "aqua:sharkdp/fd": "10.5.2",
    "aqua:junegunn/fzf": "0.76.0",
    "aqua:jqlang/jq": "1.8.2",
    "aqua:cli/cli": "2.107.0",
    # The editor's, the toolkit's and pandoc (#249); marksman's releases are named by date.
    "aqua:neovim/neovim": "0.12.7",
    "aqua:tree-sitter/tree-sitter": "0.26.13",
    "aqua:jesseduffield/lazygit": "0.68.0",
    "aqua:LuaLS/lua-language-server": "3.19.4",
    "aqua:artempyanykh/marksman": "2026-02-08",
    "aqua:sharkdp/bat": "0.27.0",
    "aqua:direnv/direnv": "2.38.2",
    "github:jgm/pandoc": "3.14",
    "npm:vscode-langservers-extracted": npm("4.10.0", "2024-05-09T00:00:00Z"),
    "npm:typescript": npm("7.0.2", "2026-07-09T00:00:00Z"),
    "npm:typescript-language-server": npm("5.3.0", "2026-07-09T00:00:00Z"),
    "npm:basedpyright": npm("1.39.9", "2026-06-28T00:00:00Z"),
    "npm:bash-language-server": npm("5.8.1", "2026-09-20T00:00:00Z"),
    "npm:dockerfile-language-server-nodejs": npm("0.15.0", "2025-10-16T00:00:00Z"),
    "npm:@microsoft/compose-language-service": npm("1.0.0", "2026-07-30T00:00:00Z"),
    "npm:yaml-language-server": npm("2.0.0", "2026-10-17T00:00:00Z"),
    "npm:@tailwindcss/language-server": npm("0.16.0", "2026-07-18T00:00:00Z"),
    "github:JohnnyMorganz/StyLua": "2.6.0",
    "aqua:hashicorp/terraform-ls": "0.39.1",
    "github:supabase-community/postgres-language-server": "0.28.2",
    "go:golang.org/x/tools/gopls": "0.25.0",
    # taplo's assets publish no digest (F10): its four sha256 sit in mise.toml too (the former manifest's).
    "github:tamasfe/taplo": {"version": "0.10.0", "platforms": {
        "linux-arm64": {"checksum": "sha256:033681d01eec8376c3fd38fa3703c79316f5e14bb013d859943b60a07bccdcc3"},
        "linux-x64": {"checksum": "sha256:8fe196b894ccf9072f98d4e1013a180306e17d244830b03986ee5e8eabeb6156"},
        "macos-arm64": {"checksum": "sha256:713734314c3e71894b9e77513c5349835eefbd52908445a0d73b0c7dc469347d"},
        "macos-x64": {"checksum": "sha256:898122cde3a0b1cd1cbc2d52d3624f23338218c91b5ddb71518236a4c2c10ef2"}}},
    # agy (F4): no release index, so its vendor archives' url and sha256 (the former manifest's) per platform.
    "http:antigravity-cli": {"version": "1.5.28", "rename_exe": "agy", "platforms": {
        platform: {"url": f"https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-5974023193100288/"
                          f"{directory}/cli_{asset}.tar.gz", "checksum": f"sha256:{digest}"}
        for platform, directory, asset, digest in (
            ("linux-arm64", "linux-arm", "linux_arm64", "5080e164544c0fd2f94bb2734e8a510d93793f0d7f0a58e62e5b9542540d7479"),
            ("linux-x64", "linux-x64", "linux_x64", "b648a39bbab6d15c9b8516395cc59a14e39ae6c3ead23dc7f9d98cfe37371613"),
            ("macos-arm64", "darwin-arm", "mac_arm64", "ea9343acb68580aa320251fc4d9573fcea11d88871b7f0fb55e42037650941ca"),
            ("macos-x64", "darwin-x64", "mac_x64", "ef2d68f91b503eef46546019098a23e657caf8156b714ae30d49d30b055a9271"))}},
    # The Rex Linux server (F4): no registry entry, so its url and sha256 per platform (the former manifest's), Linux
    # only (macOS has Rex.app).
    "http:rex": {"version": "1.0.1", "os": ["linux"], "platforms": {
        "linux-arm64": {"url": REX_URL.format(asset="rex-linux-arm64.tar.gz"),
                        "checksum": "sha256:8668f9a895c444e18c6df83094e290cdb920c5ae7cbc92eb4d3e12fc10d05cea"},
        "linux-x64": {"url": REX_URL.format(asset="rex-linux-amd64.tar.gz"),
                      "checksum": "sha256:5edbd023e837b88cc376b547ac0c8408091930ba61cb941e5b429da1e22a19ac"}}},
    # The 1Password CLI (#249): 1Password's own archives on cache.agilebits.com, url and sha256 per platform (each op
    # checked against its op.sig with 1Password's code-signing key at the move).
    "http:1password-cli": {"version": "2.43.0", "platforms": {
        platform: {"url": f"{OP_URL}op_{asset}_v2.43.0.zip", "checksum": f"sha256:{digest}"}
        for platform, asset, digest in (
            ("linux-arm64", "linux_arm64", "1c346b87679da8e9457a0a2895501c5a3b9289f00f3bfdfdfdffd485eddf9857"),
            ("linux-x64", "linux_amd64", "bf8618bc435d44f024459f31c7e6c55f7497dcc4f05caf0168c59edd1facc751"),
            ("macos-arm64", "darwin_arm64", "daa3d58fd20852a40607c1f0f7b4e1cc982c266e0894568d7ac3fdc8e70b9a3e"),
            ("macos-x64", "darwin_amd64", "6ca833956fc1a7f87e957f94285557205f97e0cd741bc0bd8e3cc9e60f24ea7e"))}},
    # antidote (#262): one source archive, its url and sha256 on each platform.
    ANTIDOTE_KEY: {"version": "2.4.0", "platforms": {
        platform: {"url": ANTIDOTE_URL, "checksum": ANTIDOTE_SHA256}
        for platform in ("linux-arm64", "linux-x64", "macos-arm64", "macos-x64")}},
}


def version(value: str | dict[str, Any]) -> str:
    """A mise.toml key's exact version (a plain string, or a table's version)."""
    return value["version"] if isinstance(value, dict) else value

# The executable the fake mise installs for a key, as its release does; any other key gets one named after its last
# segment.
EXECUTABLES = {"aqua:jesseduffield/lazydocker": "lazydocker", "aqua:kubernetes/kubernetes/kubectl": "kubectl",
               "aqua:helm/helm": "helm", "aqua:Azure/kubelogin": "kubelogin", "aqua:derailed/k9s": "k9s",
               "aqua:stern/stern": "stern", "aqua:argoproj/argo-cd": "argocd",
               "aqua:anthropics/claude-code": "claude", "aqua:openai/codex": "codex", "http:antigravity-cli": "agy",
               "aqua:gitlab.com/gitlab-org/cli": "glab", "aqua:astral-sh/uv": "uv", "aqua:mikefarah/yq": "yq",
               "github:ast-grep/ast-grep": "ast-grep", WORKTRUNK: "wt", "aqua:BurntSushi/ripgrep": "rg",
               "aqua:cli/cli": "gh", "aqua:mvdan/sh": "shfmt", "aqua:neovim/neovim": "nvim", "http:1password-cli": "op",
               "aqua:koalaman/shellcheck": "shellcheck", "aqua:rhysd/actionlint": "actionlint", "aqua:sharkdp/fd": "fd",
               "aqua:junegunn/fzf": "fzf", "aqua:jqlang/jq": "jq"}
# Each release-backed mise key's locked downloads are its upstream's own release assets: Azure/kubelogin's, never
# int128's (F11).
MISE_URLS = {
    "go": "https://dl.google.com/go/go1.27.5.",
    "aqua:jesseduffield/lazydocker": "https://github.com/jesseduffield/lazydocker/releases/download/v0.25.2/",
    "aqua:gitleaks/gitleaks": "https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/",
    "aqua:hadolint/hadolint": "https://github.com/hadolint/hadolint/releases/download/v2.16.1/",
    "aqua:nektos/act": "https://github.com/nektos/act/releases/download/v0.2.99/",
    "aqua:wagoodman/dive": "https://github.com/wagoodman/dive/releases/download/v0.13.1/",
    "aqua:kubernetes/kubernetes/kubectl": "https://dl.k8s.io/v1.37.4/bin/",
    "aqua:helm/helm": "https://get.helm.sh/helm-v4.3.3-",
    "aqua:Azure/kubelogin": "https://github.com/Azure/kubelogin/releases/download/v0.2.22/",
    "aqua:derailed/k9s": "https://github.com/derailed/k9s/releases/download/v0.60.0/",
    "aqua:stern/stern": "https://github.com/stern/stern/releases/download/v1.35.0/",
    "aqua:argoproj/argo-cd": "https://github.com/argoproj/argo-cd/releases/download/v3.6.6/",
    "github:tamasfe/taplo": "https://github.com/tamasfe/taplo/releases/download/0.10.0/",
    "github:JohnnyMorganz/StyLua": "https://github.com/JohnnyMorganz/StyLua/releases/download/v2.6.0/",
    "aqua:hashicorp/terraform-ls": "https://releases.hashicorp.com/terraform-ls/0.39.1/",
    "github:supabase-community/postgres-language-server":
        "https://github.com/supabase-community/postgres-language-server/releases/download/0.28.2/",
    # Claude Code's GitHub release tarballs (each holds the very binary the former downloads.claude.ai pin named,
    # CLAUDE_BINARY_SHA256), Codex's whole codex-package archives, agy's vendor archives.
    "aqua:anthropics/claude-code": "https://github.com/anthropics/claude-code/releases/download/v2.1.341/claude-",
    "aqua:openai/codex": "https://github.com/openai/codex/releases/download/rust-v0.177.1/codex-package-",
    "http:antigravity-cli": "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-5974023193100288/",
    "github:herdrdev/herdr": "https://github.com/herdrdev/herdr/releases/download/v0.9.5/",
    "aqua:max-sixty/worktrunk": "https://github.com/max-sixty/worktrunk/releases/download/v0.84.0/worktrunk-",
    "http:rex": REX_URL.format(asset=""),
    "aqua:astral-sh/uv": "https://github.com/astral-sh/uv/releases/download/0.13.9/uv-",
    # yq's raw release binaries (the former manifest pinned its tarballs: other digests).
    "aqua:mikefarah/yq": "https://github.com/mikefarah/yq/releases/download/v4.54.3/yq_",
    "github:ast-grep/ast-grep": "https://github.com/ast-grep/ast-grep/releases/download/0.51.3/app-",
    "aqua:gitlab.com/gitlab-org/cli": "https://gitlab.com/gitlab-org/cli/-/releases/v1.131.0/downloads/glab_1.131.0_",
    # #249: each upstream's own release assets.
    "aqua:koalaman/shellcheck": "https://github.com/koalaman/shellcheck/releases/download/v0.11.0/shellcheck-v0.11.0.",
    "aqua:mvdan/sh": "https://github.com/mvdan/sh/releases/download/v3.14.1/shfmt_v3.14.1_",
    "aqua:rhysd/actionlint": "https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_",
    "aqua:BurntSushi/ripgrep": "https://github.com/BurntSushi/ripgrep/releases/download/16.0.0/ripgrep-16.0.0-",
    "aqua:sharkdp/fd": "https://github.com/sharkdp/fd/releases/download/v10.5.2/fd-v10.5.2-",
    "aqua:junegunn/fzf": "https://github.com/junegunn/fzf/releases/download/v0.76.0/fzf-0.76.0-",
    "aqua:jqlang/jq": "https://github.com/jqlang/jq/releases/download/jq-1.8.2/jq-",
    "aqua:cli/cli": "https://github.com/cli/cli/releases/download/v2.107.0/gh_2.107.0_",
    "aqua:neovim/neovim": "https://github.com/neovim/neovim/releases/download/v0.12.7/nvim-",
    "aqua:tree-sitter/tree-sitter": "https://github.com/tree-sitter/tree-sitter/releases/download/v0.26.13/tree-sitter-",
    "aqua:jesseduffield/lazygit": "https://github.com/jesseduffield/lazygit/releases/download/v0.68.0/lazygit_0.68.0_",
    "aqua:LuaLS/lua-language-server":
        "https://github.com/LuaLS/lua-language-server/releases/download/3.19.4/lua-language-server-3.19.4-",
    "aqua:artempyanykh/marksman": "https://github.com/artempyanykh/marksman/releases/download/2026-02-08/marksman-",
    "aqua:sharkdp/bat": "https://github.com/sharkdp/bat/releases/download/v0.27.0/bat-v0.27.0-",
    "aqua:direnv/direnv": "https://github.com/direnv/direnv/releases/download/v2.38.2/direnv.",
    "github:jgm/pandoc": "https://github.com/jgm/pandoc/releases/download/3.14/pandoc-3.14-",
    "http:1password-cli": OP_URL,
    ANTIDOTE_KEY: ANTIDOTE_URL,
    "node": "https://nodejs.org/dist/v24.24.0/node-v24.24.0-",
}
# The sha256 the former manifest pinned for each release download: mise.lock holds exactly the same artifacts.
FORMER_SHA256 = {
    "github:tamasfe/taplo": MISE["github:tamasfe/taplo"]["platforms"],  # type: ignore[index]
    "github:JohnnyMorganz/StyLua": {
        "macos-arm64": "dab9b66d340ca5ffc8225211f1dcf89b84783e09b8cbec8c518497eba81f3c42",
        "macos-x64": "90779aa873837b2dff8eb3361bd27950303914c24265a59cae0a0d0629d71585",
        "linux-x64": "a485f72bbfa22e4642e77a84b5edc2611a5cab7477b34e2e709dd8f78e919895",
        "linux-arm64": "8e67539e5fdf7a81cd03cf592b0df18d3bb96ee17a5ea5d9bf67b86387b903b0"},
    "aqua:hashicorp/terraform-ls": {
        "macos-arm64": "07748aa989fc3b9f6e4538ff83bc2e607ebc20c7587ce6556ae555d631e70b1b",
        "macos-x64": "25814afdbec9163de4ad8db58960195b9fc65ddc5405a5df7163bbdbd08b5325",
        "linux-x64": "fe2a158e4a1a8ec8047dae9e06c439b468412aa579929ba28b2e1258cedef9c0",
        "linux-arm64": "a72a6d9f72580cfc30cc06d3c973fd5f55790f62e3ddb195998435070d9af36d"},
    "github:supabase-community/postgres-language-server": {
        "macos-arm64": "e6d113284280977265e9d9000a47d9600d0fb58fe6d5d076726328678f5a66ec",
        "macos-x64": "8c709d766ea9c6715a150dbca7c9c0e07dc0b6e585ba329449b0a22839921eca",
        "linux-x64": "82ff82e39be65824378afa5d02626a1b42e8d8e48f97cb4938e4d477c8a9be52",
        "linux-arm64": "7be7de3660df047fd712f8fca4d6c42ecf1515daad952715eb02e29053ce256c"},
    "github:herdrdev/herdr": {
        "macos-arm64": "fb77c2232a05a8035421382c894392f4174e4e38a18e48af3dd0290157c3a7e2",
        "macos-x64": "5fb0a908ec7f6745e3e245738b06bfad56c46391c391ab3c0955fbead01f1369",
        "linux-x64": "14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d",
        "linux-arm64": "17d7536f2da50859523680ef279dffcac8e4a235f4e46fe8da6c2ec44141897c"},
    "http:rex": MISE["http:rex"]["platforms"],  # type: ignore[index]
    # The former manifest's archive-release digests of Worktrunk 0.84.0's release archives.
    "aqua:max-sixty/worktrunk": {
        "macos-arm64": "ab996216f12c57803a791cdd94b19b46bc3110c9ae09149512be82bac9f8bed6",
        "macos-x64": "bf025e6f29efed1186825829f78c02fb7745d88dca6368886fb503ded7b9110d",
        "linux-x64": "6a6b2fe1fc630f94402b931b7120c8feecd6d10761c6f36b3aa913c041c61fd5",
        "linux-arm64": "a6435cc395fe5ac246dbf99285c7dae954f0c267cb2d8b9b3407ca882388498a"},
}
FORMER_SHA256.update({
    "aqua:openai/codex": {
        "macos-arm64": "1a293515c27c7208504829f27ccdbdff2d67061c4d9af88f848455e9d3648d02",
        "macos-x64": "4a0fde4cb6eba874cf718fccb4900c7648001ad51a618ba9c5e9282ea349591e",
        "linux-x64": "adddda54e486a41e38b700771d4bb0da1a1d51cc77a2b57dbd0ebfb08f06abf3",
        "linux-arm64": "0524f51c4a8a70af7d34b233fe637fb766283b6aa9803f73d4d9bbf0d8cde305"},
    "http:antigravity-cli": MISE["http:antigravity-cli"]["platforms"],  # type: ignore[index]
    "aqua:astral-sh/uv": {
        "linux-x64": "a7fbaff2b9a271d85c1bdb540941090fd1ce011797b4abeb48e4dcd39c2471d5",
        "linux-arm64": "0797542018e541a9288855df555c8077eed06f7a47d206362030480e8ecc9f3d"},
    "github:ast-grep/ast-grep": {
        "linux-x64": "22803eb0c5bf83164fb7fd76d4721d355ecf0c8466ef47342c1ec7d80897ca47",
        "linux-arm64": "5b44fd68e78744934b359b07badce347d4197ed50b341d50f1f99d056ecedb08"},
    "aqua:gitlab.com/gitlab-org/cli": {
        "linux-x64": "580dbca43835b47267e512476a442f6b2e8785a82b26ccacee22bd7010662b2d",
        "linux-arm64": "7c4befd271203745b674caae2a69590ea5f9c6e5dee78bd3b40ba0e2a7c74749"},
})
# The sha256 of the claude binary inside each locked tarball, checked by hand at the move (docs/bootstrap.md,
# "Package sources"): the former manifest's downloads.claude.ai pins, so the same 2.1.341 build.
CLAUDE_BINARY_SHA256 = {
    "macos-arm64": "d8764aa714ef64a5b11dfc56015586a1c93f9d013444c721a86d9bc8b1fbebcd",
    "macos-x64": "d2977486f82fc6ae92767a0858195e8cac62b68f21d83824f79ede195cd22f33",
    "linux-x64": "7ed575937424744e244f16560d71438c1f4e77f3d1487b24d153d2750eb4baaa",
    "linux-arm64": "b406fb810df10643416b6699bcab0c64a4bb6c7a766b5c09a591ae0f7d3f6b91",
}
# Keys locked without a per-platform download: npm: through an aube sidecar beside mise.lock (its whole graph, an
# sha512 per tarball), go: built from source with the host's Go and its checksum database.
NPM_SIDECARS = {key: f".mise/locks/npm-{key[4:].lstrip('@').replace('/', '-')}/{value['version']}"
                for key, value in MISE.items() if key.startswith("npm:") and isinstance(value, dict)}
GO_KEYS = ("go:golang.org/x/tools/gopls",)
# The manifest dependencies a component still takes beside its package lists (the npm: keys run on mise's node, nvm's
# retired).
COMPONENT_DEPENDENCIES = {"posting": None, "harlequin": None, "lazydocker": None, "kubernetes-azure": None,
                          "lsp-extra": None, "nvim": None, "pi": None, "browser-debug": None,
                          "toolkit": None, "dive": None, "pandoc": None, "act": None, "psql": None,
                          "redis-cli": None, "hadolint": None, "ty": None, "bash": None, "1password-cli": None,
                          "codex": None, "claude": None, "antigravity": None, "herdr": None, "rex": None,
                          "herdr-app": None, "agent-shell": None, "semgrep": None}
# Former dependency names and aliases -> the components now carrying them ([retired.dependencies]; [] = a manual step,
# docs/package-sources.md "az-log-analytics" and "Bootstrap order"; "Retired dependency names").
RETIRED = {
    **{name: ["toolkit"] for name in ("toolkit", "bat", "btop", "watch", "direnv", "tree", "pv", "gitleaks", "lazygit")},
    # The editor toolchain, curl (nvm, its last other reason, retired) and ruff left the nvim alias, base and full for
    # the nvim component; base and full also named herdr, now the herdr component's.
    **{name: ["nvim"] for name in ("nvim", "neovim", "tree-sitter", "c-compiler", "make", "unzip", "tar", "ruff", "curl")},
    # base and full also named the agent toolbelt, now the agent-shell component's, and nvm; full playwright-cli too; at
    # the end both named only git and zsh, now the git and zsh components' (rows 20 and 21).
    "base": ["agent-shell", "git", "herdr", "nvim", "toolkit", "zsh"],
    "full": ["agent-shell", "browser-debug", "git", "herdr", "nvim", "toolkit", "zsh"],
    "git": ["git"], "zsh": ["zsh"], "worktrunk": ["worktrunk"], "rex-app": ["rex"],
    # Node: nvm retired for mise's node (F7), which the pi component brings; Pi and the Playwright CLI moved to mise.
    "nvm": ["pi"], "pi-coding-agent": ["pi"], "playwright-cli": ["browser-debug"],
    **{name: [name] for name in ("herdr", "rex", "herdr-app")}, "herdr-core": [],
    # Antigen: a manual prerequisite with a sha256 check (F5, stage 8f), no longer fetched by the installer; retired for
    # antidote (#256), the zsh component's mise key since #262.
    "antigen": [],
    **{name: [name] for name in ("dive", "pandoc", "act", "psql", "redis-cli", "hadolint", "ty", "bash",
                                 "1password-cli")},
    # tfswitch: its component retired (#255), Terraform comes from a project's mise files.
    "tfswitch": [],
    "argocd": ["kubernetes-azure"], "az-log-analytics": [], "azure-cli": ["kubernetes-azure"], "helm": ["kubernetes-azure"],
    "k9s": ["kubernetes-azure"], "kubectl": ["kubernetes-azure"], "kubelogin": ["kubernetes-azure"],
    "kubernetes-azure": ["kubernetes-azure"],
    "lsp": ["nvim"], "lsp-bash": ["nvim"], "lsp-compose": ["nvim"], "lsp-docker": ["nvim"],
    "lsp-extra": ["lsp-extra"], "lsp-go": ["lsp-extra"], "lsp-js-ts": ["nvim"], "lsp-lua": ["nvim"],
    "lsp-markdown": ["nvim"], "lsp-python": ["nvim"], "lsp-rust": [], "lsp-sql": ["lsp-extra"],
    "lsp-tailwind": ["lsp-extra"], "lsp-terraform": ["lsp-extra"], "lsp-toml": ["nvim"], "lsp-web": ["nvim"],
    "lsp-yaml": ["nvim"], "stern": ["kubernetes-azure"], "stylua": ["nvim"],
    "antigravity-cli": ["antigravity"], "claude-code": ["claude"], "codex-cli": ["codex"],
    # The agent toolbelt: the former agent-shell, agent-search and agent-checks aliases and their members.
    **{name: ["agent-shell"] for name in ("agent-shell", "agent-search", "agent-checks", "uv", "yq", "shellcheck",
                                          "shfmt", "actionlint", "ast-grep", "glab", "ripgrep", "fd", "fzf", "jq", "gh",
                                          "timeout", "yamllint")},
    "semgrep": ["semgrep"],
}
# Former dependency aliases: what they named moved, the names themselves were no dependency. None is left: full and
# base named only git and zsh at the end.
RETIRED_ALIASES = ("kubernetes-azure", "lsp", "lsp-extra", "toolkit", "nvim", "base", "full", "agent-shell",
                   "agent-search", "agent-checks")
UV = {
    "posting": {"package": "posting==2.11.1", "python": "3.13", "exclude-newer": CUTOFF},
    "harlequin": {"package": "harlequin==2.18.0", "python": "3.13", "exclude-newer": CUTOFF,
                  "with": ["harlequin-postgres==1.6.0"]},
    # az extension add runs pip in az's environment (the manual az-log-analytics step).
    "azure-cli": {"package": "azure-cli==2.94.1", "python": "3.13", "exclude-newer": "2026-12-09T00:00:00Z",
                  "with": ["pip==26.3"]},
    "ty": {"package": "ty==1.4.0", "python": "3.13", "exclude-newer": "2026-12-11T00:00:00Z"},
    "ruff": {"package": "ruff==0.17.7", "python": "3.13", "exclude-newer": "2026-12-11T00:00:00Z"},  # row 71
    "yamllint": {"package": "yamllint==1.38.0", "python": "3.13", "exclude-newer": "2026-01-14T00:00:00Z"},  # row 73
    # Row 83: the day after 1.186.0 reached PyPI (2026-11-18T00:22Z).
    "semgrep": {"package": "semgrep==1.186.0", "python": "3.13", "exclude-newer": "2026-11-19T00:00:00Z"},
    # Row 44: glances, btop's replacement (#249), the day after 5.0.0 reached PyPI (2026-12-05T10:09Z).
    "glances": {"package": "glances==5.0.0", "python": "3.13", "exclude-newer": "2026-12-06T00:00:00Z"},
}
# Optional groups are opt-in components, never a platform default or an alias (G7); agent-shell is no default either:
# the harnesses imply it (IMPLIES).
# herdr and rex: the multiplexer backends, opt-in since one backend per machine (#239): the machine's choice selects one.
OPT_IN = ("posting", "lazydocker", "harlequin", "kubernetes-azure", "nvim", "lsp-extra", "toolkit", "dive", "pandoc",
          "act", "psql", "redis-cli", "hadolint", "ty", "bash", "1password-cli", "herdr-app", "semgrep",
          "agent-shell", "herdr", "rex")
# The default components whose packages moved to the lists: every platform's.
DEFAULT_PACKAGE_COMPONENTS = {name: ("darwin", "linux", "default") for name in (
    "git", "zsh", "worktrunk", "codex", "pi", "claude", "antigravity")}
# Former manifest dependencies whose install code left with their move (az-log-analytics and lsp-rust: to manual steps).
MOVED = ("posting", "lazydocker", "harlequin", *(name for name in RETIRED if name not in RETIRED_ALIASES), "lsp-extra")
LOCK_PLATFORMS = ("linux-arm64", "linux-x64", "macos-arm64", "macos-x64")
MISE_DIRS = ("MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR", "MISE_CONFIG_DIR")
# The system tools the install and the fakes use, linked into a directory of their own: no system directory is on
# PATH, so a real mise, uv, brew, pacman or sudo of the machine is never found.
SYSTEM_TOOLS = ("sh", "bash", "env", "cat", "mkdir", "chmod", "basename", "git", "ls", "tr")  # bash: the Pi shim
# Any download through Python's urllib fails fast instead of reaching the network.
NO_NETWORK = {name: "http://127.0.0.1:9" for name in ("http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
                                                      "all_proxy", "ALL_PROXY")}

# Each fake appends its argv to $FAKE_LOG; mise also its view of the environment and working directory, its whole
# environment at install ($FAKE_LOG.env) and what its configuration directory holds ($FAKE_LOG.config-dir). It installs
# under $MISE_DATA_DIR/installs, as mise does: a key of EXECUTABLES as its release does (<name>/<version>), any other
# key as one executable named after the key's last segment, in a directory named after the key; antidote (no
# executable) as its source tree, antidote.zsh and functions/, answering `mise where` ($FAKE_ANTIDOTE_WHERE when set). Its uv
# is the fake uv
# (in fake-uv beside its directory, off PATH: no system uv unless a test puts one there), so the uv tool installs run
# through the mise-installed uv are recorded too.
# The npm: keys whose ~/.local/bin commands are managed shims onto mise's node: the executable and script their
# package.json `bin` names. The fake lays out node as mise does (bin/ with node, npm and npx) and these packages under
# node_modules, answering `mise where` with their install directory.
NPM_BINS = {PI_KEY: ("pi", "dist/bundle/cli.js"), PLAYWRIGHT_KEY: ("playwright-cli", "playwright-cli.js")}
FAKE = """#!/bin/sh
printf '%s\\n' "$(basename "$0") $*" >> "$FAKE_LOG"
"""
FAKE_MISE = FAKE + """printf 'mise-env %s %s %s %s\\n' "$MISE_GLOBAL_CONFIG_FILE" "$MISE_LOCKED" "$MISE_DATA_DIR" "$PWD" >> "$FAKE_LOG"
installs="$MISE_DATA_DIR/installs"
tool() {
  case "$1" in
""" + "".join(f"    {key}) echo {name} {version(MISE[key])} ;;\n" for key, name in EXECUTABLES.items()) + """    *) name="${1##*/}"; echo "${name#*:}" "$(printf %s "$1" | tr ':/@' '___')" ;;
  esac
}
""" + f'node_dir="$installs/node/{version(MISE[NODE])}/bin"\n' + f'go_dir="$installs/go/{version(MISE["go"])}/bin"\n' + f'antidote_dir="$installs/http-antidote/{version(MISE[ANTIDOTE_KEY])}"\n' + """where() {
  case "$1" in
    http:antidote) echo "${FAKE_ANTIDOTE_WHERE-$antidote_dir}" ;;
""" + "".join(f'    {key}) echo "$installs/{key[4:].lstrip("@").replace("/", "-")}/{version(MISE[key])}" ;;\n'
              for key in NPM_BINS) + """  esac
}
case "$1" in
  install) env > "$FAKE_LOG.env"; ls -A "$MISE_CONFIG_DIR" > "$FAKE_LOG.config-dir"; shift 2
    for key in "$@"; do
      if [ "$key" = node ]; then
        mkdir -p "$node_dir"
        for name in node npm npx; do printf '#!/bin/sh\\necho %s\\n' "$name" > "$node_dir/$name"; chmod 755 "$node_dir/$name"; done
        continue
      fi
      if [ "$key" = go ]; then  # the pinned Go the go sync roots build with (fixture_tree.FAKE_PINNED_GO)
        mkdir -p "$go_dir" && cat > "$go_dir/go" <<'FAKE_GO_EOF'
""" + FAKE_PINNED_GO + """FAKE_GO_EOF
        chmod 755 "$go_dir/go"
        continue
      fi
      if [ "$key" = http:antidote ]; then
        mkdir -p "$antidote_dir/functions" && printf '# antidote\\n' > "$antidote_dir/antidote.zsh"
        continue
      fi
      root=$(where "$key")
      if [ -n "$root" ]; then
        package="$root/node_modules/${key#npm:}"; mkdir -p "$package"
        case "$key" in
""" + "".join(f"""          {key}) printf '{{"bin": {{"{name}": "{script}"}}}}\\n' > "$package/package.json"
            file="$package/{script}"; mkdir -p "${{file%/*}}"; printf '// {name}\\n' > "$file" ;;
""" for key, (name, script) in NPM_BINS.items()) + """        esac
        continue
      fi
      set -- $(tool "$key"); dir="$installs/$1/$2"
      mkdir -p "$dir" && printf '#!/bin/sh\\necho %s\\n' "$1" > "$dir/$1" && chmod 755 "$dir/$1" && printf 'license\\n' > "$dir/LICENSE"
      if [ "$1" = uv ]; then cat "${0%/*}/../fake-uv/uv" > "$dir/uv"; fi
    done ;;
  bin-paths) if [ "$2" = node ]; then echo "$node_dir"; else set -- $(tool "$2"); echo "$installs/$1/$2"; fi ;;
  where) where "$2" ;;
esac
"""
FAKE_UV = FAKE + """[ "$1" = "--version" ] && echo "uv 0.13.9"
[ "$1" = "tool" ] && printf 'uv-env %s %s\\n' "$UV_TOOL_DIR" "$UV_TOOL_BIN_DIR" >> "$FAKE_LOG"
exit 0
"""
# pacman -T prints the unsatisfied packages ($FAKE_MISSING) and exits 127 when there are any; -Qqo names a file's
# owner as pkg-<its name>.
FAKE_PACMAN = FAKE + """if [ "$1" = "-T" ] && [ -n "$FAKE_MISSING" ]; then echo "$FAKE_MISSING"; exit 127; fi
if [ "$1" = "-Qqo" ]; then echo "pkg-$(basename "$2")"; fi
exit 0
"""
FAKE_BREW = FAKE + """for arg in "$@"; do case "$arg" in --file=*) cat "${arg#--file=}" >> "$FAKE_LOG" ;; esac; done
"""


def package_lists() -> ModuleType:
    """The package_lists module; missing, the check fails as an assertion, not as a collection error."""
    try:
        return importlib.import_module("package_lists")
    except ImportError as error:
        raise AssertionError(f"installer/lib/loomatic_installer/package_lists.py is missing: {error}") from error


def read_toml(relative: str) -> dict[str, Any]:
    path = ROOT / relative
    if not path.is_file():
        raise AssertionError(f"{relative} is missing")
    return tomllib.loads(path.read_text())


def entries(relative: str) -> list[str]:
    path = ROOT / relative
    if not path.is_file():
        raise AssertionError(f"{relative} is missing")
    return [line.split("#", 1)[0].strip() for line in path.read_text().splitlines()
            if line.split("#", 1)[0].strip()]


class PackageListTableTests(unittest.TestCase):
    def test_the_manifest_and_the_lists_hold_exactly_the_moved_rows(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        self.assertEqual(validate_manifest(manifest), [])
        declared = {name: config["packages"] for name, config in manifest["components"].items()
                    if config.get("packages")}
        self.assertEqual(declared, PACKAGES)
        for name, wanted in COMPONENT_DEPENDENCIES.items():
            self.assertEqual(manifest["components"][name].get("dependencies"), wanted, name)
        self.assertEqual({name: config["implies"] for name, config in manifest["components"].items()
                          if "implies" in config}, IMPLIES)
        for relative, lines in BREW.items():
            self.assertEqual(entries(relative), lines, relative)
        self.assertEqual(entries("installer/linux-packages.txt"), DISTRO)
        self.assertEqual(read_toml("installer/mise.toml"), {"tools": MISE})
        self.assertEqual(read_toml("installer/uv-tools.toml"), {"tools": UV})
        # The install code of a moved row left with it, and the dependency engine with the last of them (#239): no
        # dependency table, alias or default dependency is left to name one.
        self.assertFalse({"dependencies", "aliases"} & set(manifest), manifest.keys())
        self.assertNotIn("dependencies", manifest["defaults"])
        for name in OPT_IN:
            for platform, names in manifest["defaults"]["components"].items():
                self.assertNotIn(name, names, f"{name} is a {platform} default")
        # The default components that moved theirs stay defaults (the Herdr TUI and the Rex Linux server are the opt-in
        # backends' now), and no former name of theirs is a default dependency.
        for name, platforms in DEFAULT_PACKAGE_COMPONENTS.items():
            for platform in platforms:
                self.assertIn(name, manifest["defaults"]["components"][platform], f"{name} is no {platform} default")
        # A retired name maps to the components now carrying it.
        self.assertEqual(manifest["retired"]["dependencies"], RETIRED)
        for name, components in RETIRED.items():
            for component in components:
                self.assertIn(component, manifest["components"], name)
        # One line per key, sorted: each group's pull request adds its own lines (merges stay line-local).
        lines = [line.split(" = ")[0] for line in (INSTALLER / "manifest.toml").read_text().partition(
            "[retired.dependencies]\n")[2].partition("\n\n")[0].splitlines()]
        self.assertEqual(lines, sorted(RETIRED), "[retired.dependencies]: one line per key, sorted")
        lists = package_lists()
        self.assertEqual(lists.problems(lists.load(ROOT), manifest), [])

    def test_the_rex_server_and_the_rex_shim_never_share_a_platform(self) -> None:
        # The two writers of ~/.local/bin/rex never meet: the shim syncs on darwin only, the server binary installs on
        # Linux only (its mise key's os); on Linux the rex component, a machine's backend there, syncs no file and so is only its
        # package step and rex skill setup. Rex.app's cask is macOS's only (the Brewfile serves no other platform).
        manifest = load_manifest(INSTALLER / "manifest.toml")
        roots = manifest["components"]["rex"]["sync_roots"]
        shim = [root for root in roots if root["target"] == "~/.local/bin/rex"]
        self.assertEqual([root.get("platform") for root in shim], ["darwin"])
        self.assertTrue(all(root.get("platform") == "darwin" for root in roots), "a rex sync root installs on Linux")
        self.assertEqual(read_toml("installer/mise.toml")["tools"].get("http:rex", {}).get("os"), ["linux"])
        lists = package_lists()
        loaded = lists.load(ROOT)
        # On macOS, rex-app-settings is a Go command (#308): the go key and mise come with it.
        self.assertEqual(lists.selection(loaded, manifest, ["rex"], "darwin"),
                         {"brew": ["rex-app", "mise"], "distro": [], "mise": ["go"], "uv": []})
        self.assertEqual(lists.selection(loaded, manifest, ["rex"], "linux"),
                         {"brew": [], "distro": ["mise"], "mise": ["http:rex"], "uv": []})

    def test_mises_antidote_is_the_tag_of_the_access_only_checkout(self) -> None:
        # #262: the full profile's antidote (installer/mise.toml's http:antidote) and the access-only profile's pinned
        # checkout (bootstrap_app.local) are one release: the same version, the archive of the tag the checkout's commit
        # carries. A pin bump moves both.
        local = importlib.import_module("bootstrap_app.local")
        antidote = read_toml("installer/mise.toml")["tools"].get(ANTIDOTE_KEY)
        self.assertIsNotNone(antidote, f"installer/mise.toml has no {ANTIDOTE_KEY}")
        assert antidote is not None
        self.assertEqual(getattr(local, "MISE_ANTIDOTE", None), ANTIDOTE_KEY)
        self.assertEqual((local.ANTIDOTE_VERSION, local.ANTIDOTE_COMMIT),
                         (f"v{antidote['version']}", "db7fc72fe4def06248893584f43857c0858a7a3e"))
        for platform, entry in antidote["platforms"].items():
            self.assertEqual(entry["url"], f"https://github.com/mattmc3/antidote/archive/refs/tags/"
                                           f"{local.ANTIDOTE_VERSION}.tar.gz", platform)

    def test_the_former_system_keys_are_mise_toml_keys(self) -> None:
        # report_system_copies runs for the keys of FORMER_SYSTEM_KEYS (#249): a renamed or removed mise.toml key would
        # silently drop its tool's report.
        self.assertLessEqual(FORMER_SYSTEM_KEYS, set(read_toml("installer/mise.toml")["tools"]))

    def test_the_runtime_probes_check_the_mise_toml_pins(self) -> None:
        # check_provider_smoke.py (Herdr), check_rex_runtime.py and check_worktrunk_runtime.py compare the installed version
        # with installer/mise.toml's.
        tools = read_toml("installer/mise.toml")["tools"]
        for probe, attribute, pinned in (("check_provider_smoke", "PINNED", version(tools["github:herdrdev/herdr"])),
                                         ("check_rex_runtime", "PIN", version(tools["http:rex"])),
                                         ("check_worktrunk_runtime", "PIN", version(tools[WORKTRUNK]))):
            with self.subTest(probe):
                module = importlib.import_module(probe)
                self.assertEqual((getattr(module, attribute, None), pinned),
                                 ({"check_provider_smoke": "0.9.5", "check_rex_runtime": "1.0.1",
                                   "check_worktrunk_runtime": "0.84.0"}[probe],) * 2)

    def test_the_mise_lock_is_readable_by_the_oldest_mise_and_covers_every_platform(self) -> None:
        lock = read_toml("installer/mise.lock")
        # mise 2026.11.8 reads lockfile format 4 at most (docs/package-sources.md, "mise rules"): never mise lock --upgrade.
        self.assertLessEqual(lock["lockfile_version"], 4)
        self.assertEqual(set(MISE_URLS) | set(NPM_SIDECARS) | set(GO_KEYS), set(MISE))
        for key, value in MISE.items():
            self.assertIn(key, lock["tools"], "installer/mise.lock does not lock it")
            pinned = version(value)
            locked = [entry for entry in lock["tools"][key] if entry["version"] == pinned]
            self.assertEqual(len(locked), 1, key)
            if key in NPM_SIDECARS:
                # The aube sidecar: the package's exact pin and its whole graph, committed beside mise.lock.
                self.assertEqual(locked[0]["aube"]["path"], NPM_SIDECARS[key], key)
                self.assertRegex(locked[0]["aube"]["digest"], r"^sha256:[0-9a-f]{64}$", key)
                sidecar = INSTALLER / NPM_SIDECARS[key]
                self.assertEqual(json.loads((sidecar / "package.json").read_text())["dependencies"],
                                 {key[4:]: pinned}, key)
                # The graph's root entry, as aube writes it (a scoped name quoted).
                self.assertRegex((sidecar / "aube-lock.yaml").read_text(),
                                 rf"(?m)^  '?{re.escape(key[4:])}@{re.escape(pinned)}'?:$", key)
                continue
            if key in GO_KEYS:
                self.assertNotIn("platforms.linux-x64", locked[0], key)  # Go's checksum database, not a download
                continue
            # A key limited to some systems (os, mise's names: rex on Linux) is locked for exactly their platforms.
            systems = value.get("os") if isinstance(value, dict) else None
            platforms = [platform for platform in LOCK_PLATFORMS if not systems or platform.split("-")[0] in systems]
            self.assertEqual(sorted(name for name in locked[0] if name.startswith("platforms.")),
                             [f"platforms.{platform}" for platform in platforms], key)
            for platform in platforms:
                entry = locked[0].get(f"platforms.{platform}", {})
                self.assertRegex(entry.get("checksum", ""), r"^sha256:[0-9a-f]{64}$", f"{key} {platform}")
                self.assertTrue(entry.get("url", "").startswith(MISE_URLS[key]), f"{key} {platform}")
                # The former manifest pinned the Linux-only toolbelt keys for Linux only (macOS took Homebrew's).
                if platform in FORMER_SHA256.get(key, {}):
                    former = FORMER_SHA256[key][platform]
                    former = former["checksum"] if isinstance(former, dict) else f"sha256:{former}"
                    self.assertEqual(entry["checksum"], former, f"{key} {platform}")
            if key.startswith("http:"):
                # F4: the lock holds mise.toml's own url per platform, and the rename (agy) it installs under, if any.
                options = {"rename_exe": value["rename_exe"]} if "rename_exe" in value else None
                self.assertEqual(locked[0].get("options"), options, key)
                for platform in platforms:
                    self.assertEqual(locked[0][f"platforms.{platform}"]["url"], value["platforms"][platform]["url"],
                                     f"{key} {platform}")
        # Every committed sidecar belongs to a key.
        self.assertEqual(sorted(str(path.relative_to(INSTALLER)) for path in (INSTALLER / ".mise/locks").glob("*/*")),
                         sorted(NPM_SIDECARS.values()))

    def test_a_retired_dependency_maps_only_to_components_and_is_no_current_name(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        self.assertIn("dependencies", manifest.get("retired", {}), "installer/manifest.toml has no [retired.dependencies]")
        # A current dependency or alias under a retired name cannot happen any more: the tables are refused whole (#239).
        for mutate, expected in (
                (lambda broken: broken["retired"]["dependencies"].__setitem__("kubectl", ["kubectl"]),
                 "retired.dependencies.kubectl must list the component names"),
                (lambda broken: broken["retired"]["dependencies"].__setitem__("helm", "kubernetes-azure"),
                 "retired.dependencies.helm must list the component names"),
                (lambda broken: broken["retired"].__setitem__("components", {}),
                 "retired must hold only a dependencies table")):
            with self.subTest(expected):
                broken = load_manifest(INSTALLER / "manifest.toml")
                mutate(broken)
                self.assertTrue(any(expected in issue for issue in validate_manifest(broken)),
                                validate_manifest(broken))
        self.assertEqual(validate_manifest(manifest), [])

    def test_a_component_naming_npm_keys_names_node_and_node_is_mises_core_tool(self) -> None:
        # Every npm: key runs on mise's node, which mise must install first (it refuses an npm: tool whose configured
        # node is missing): a component naming one names node too. node is a core tool, the one bare key allowed.
        manifest = load_manifest(INSTALLER / "manifest.toml")
        lists = package_lists()
        loaded = lists.load(ROOT)
        self.assertEqual(lists.problems(loaded, manifest), [])
        for name in ("nvim", "lsp-extra", "pi", "browser-debug"):
            with self.subTest(name):
                broken = json.loads(json.dumps(manifest))
                keys = broken["components"][name].get("packages", {}).get("mise", [])
                self.assertIn(NODE, keys, f"{name} names no node beside its npm: keys")
                keys.remove(NODE)
                self.assertIn(f"components.{name}.packages.mise names npm: keys without node, which runs them and mise "
                              "installs first", lists.problems(loaded, broken))
        loaded.mise["kubectl"] = {"version": "1.37.4"}
        self.assertTrue(any("kubectl must name its backend" in issue for issue in lists.problems(loaded, manifest)))

    def test_implies_names_other_components_only(self) -> None:
        for value in (["no-such-component"], ["claude"], [], "agent-shell"):
            with self.subTest(value):
                broken = load_manifest(INSTALLER / "manifest.toml")
                broken["components"]["claude"]["implies"] = value
                self.assertIn("components.claude.implies must be a non-empty list of other components",
                              validate_manifest(broken))

    def test_implies_names_dependencies_kind_components_only(self) -> None:
        # A configuration-only sync keeps a dependencies-kind component the home lacks out of the record; a
        # file-syncing one would be synced and recorded there.
        for target in ("posting", "nvim", "codex"):
            with self.subTest(target):
                broken = load_manifest(INSTALLER / "manifest.toml")
                broken["components"]["claude"]["implies"] = ["agent-shell", target]
                self.assertIn("components.claude.implies must name dependencies-kind components only",
                              validate_manifest(broken))

    def test_implies_refuses_a_cycle_through_other_components(self) -> None:
        for cycle in (("agent-shell", "lazydocker"), ("agent-shell", "lazydocker", "toolkit")):
            with self.subTest(" -> ".join(cycle)):
                broken = load_manifest(INSTALLER / "manifest.toml")
                for name, target in zip(cycle, cycle[1:] + cycle[:1]):
                    broken["components"][name]["implies"] = [target]
                found = validate_manifest(broken)
                self.assertTrue(any(issue.endswith(".implies forms a cycle") for issue in found), found)
                broken["components"][cycle[-1]].pop("implies")  # the same chain, open: no cycle
                self.assertEqual(validate_manifest(broken), [])

    def test_inconsistent_lists_are_problems(self) -> None:
        lists = package_lists()
        manifest = load_manifest(INSTALLER / "manifest.toml")
        lock_format = "lockfile_version must be an integer from 1 to 4"
        lazydocker = '"aqua:jesseduffield/lazydocker" = "0.25.2"'
        cases = [
            (lock_format, "installer/mise.lock", "lockfile_version = 4", "lockfile_version = 5"),
            (lock_format, "installer/mise.lock", "lockfile_version = 4", "lockfile_version = true"),
            (lock_format, "installer/mise.lock", "lockfile_version = 4", "lockfile_version = 0"),
            ("belongs to no component's packages", "installer/linux-packages.txt", "\nmise\n", "\nmise\nhtop\n"),
            ("never a registry short name", "installer/mise.toml", '"aqua:jesseduffield/lazydocker"', '"lazydocker"'),
            # A release named by its full date is an exact pin (marksman's, #249); a partial date or latest is not.
            ("marksman must pin an exact version, not '2026-02'", "installer/mise.toml",
             '"aqua:artempyanykh/marksman" = "2026-02-08"', '"aqua:artempyanykh/marksman" = "2026-02"'),
            ("marksman must pin an exact version, not 'latest'", "installer/mise.toml",
             '"aqua:artempyanykh/marksman" = "2026-02-08"', '"aqua:artempyanykh/marksman" = "latest"'),
            # mise's name is macos: darwin would match no platform and skip every checksum check.
            ("os names darwin", "installer/mise.toml", lazydocker,
             '"aqua:jesseduffield/lazydocker" = { version = "0.25.2", os = ["linux", "darwin"] }'),
            ("tools.posting.package must be", "installer/uv-tools.toml", "posting==2.11.1", "posting>=2.11.1"),
            ("tools.posting.exclude-newer", "installer/uv-tools.toml", f'exclude-newer = "{CUTOFF}"\n\n',
             'exclude-newer = "yesterday"\n\n'),
            ("no sha256 checksum for linux-x64", "installer/mise.lock", 'checksum = "sha256:0d9dbfc2',
             'checksum = "md5:0d9dbfc2'),
            # An npm: key keeps its cutoff and its aube sidecar (F6); a go: key needs no download checksum.
            ("npm:basedpyright must set minimum_release_age", "installer/mise.toml",
             '"npm:basedpyright" = { version = "1.39.9", minimum_release_age = "2026-06-28T00:00:00Z" }',
             '"npm:basedpyright" = "1.39.9"'),
            ("npm:basedpyright 1.39.9 has no aube sidecar", "installer/mise.lock",
             'aube = { path = ".mise/locks/npm-basedpyright/1.39.9", digest = "sha256:',
             'aube = { path = ".mise/locks/npm-basedpyright/1.39.9", digest = "md5:'),
            ("must be a .mise/locks directory", "installer/mise.lock", 'path = ".mise/locks/npm-basedpyright/',
             'path = "../npm-basedpyright/'),
            ("sidecar .mise/locks/npm-basedpyright/1.39.9 lacks aube-lock.yaml",
             "installer/.mise/locks/npm-basedpyright/1.39.9/aube-lock.yaml", "lockfileVersion", None),
            ("go:golang.org/x/tools/gopls 0.25.0 must be locked exactly once", "installer/mise.lock",
             '[[tools."go:golang.org/x/tools/gopls"]]\nversion = "0.25.0"',
             '[[tools."go:golang.org/x/tools/gopls"]]\nversion = "0.24.0"'),
        ]
        for expected, relative, old, new in cases:
            with self.subTest(expected, new=new), tempfile.TemporaryDirectory() as raw:
                root = Path(raw)
                for name in ("Brewfile", "Brewfile.optional", "linux-packages.txt", "mise.toml", "mise.lock",
                             "uv-tools.toml"):
                    (root / "installer").mkdir(exist_ok=True)
                    shutil.copy(INSTALLER / name, root / "installer" / name)
                shutil.copytree(INSTALLER / ".mise", root / "installer/.mise")
                self.assertEqual(lists.problems(lists.load(root), manifest), [])  # the copy itself is consistent
                text = (root / relative).read_text()
                self.assertIn(old, text)
                if new is None:
                    (root / relative).unlink()
                else:
                    (root / relative).write_text(text.replace(old, new, 1))
                found = lists.problems(lists.load(root), manifest)
                self.assertTrue(any(expected in issue for issue in found), found)


class PackageStepTests(unittest.TestCase):
    def setUp(self) -> None:
        tempdir = tempfile.TemporaryDirectory(prefix="package-lists-")
        self.addCleanup(tempdir.cleanup)
        self.root = Path(tempdir.name).resolve()
        self.home, self.bin, self.log = self.root / "home", self.root / "bin", self.root / "calls.log"
        self.home.mkdir()
        self.bin.mkdir()
        self.log.touch()
        self.tools = self.root / "tools"
        self.tools.mkdir()
        for tool in SYSTEM_TOOLS:
            found = shutil.which(tool)
            if found is None:
                raise AssertionError(f"{tool} is not on PATH: these tests need it")
            (self.tools / tool).symlink_to(found)
        self.installs = self.root / "mise/mise_data_dir/installs"  # under MISE_DATA_DIR (env), as mise installs
        self.missing = ""
        for name, body in (("mise", FAKE_MISE), ("pacman", FAKE_PACMAN), ("brew", FAKE_BREW), ("sudo", FAKE),
                           ("systemctl", FAKE)):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        # The uv mise installs (FAKE_MISE copies it); a test that wants a system uv on PATH calls system_uv.
        (self.root / "fake-uv").mkdir()
        (self.root / "fake-uv/uv").write_text(FAKE_UV)
        (self.root / "fake-uv/uv").chmod(0o755)

    def system_uv(self) -> Path:
        """A uv on PATH outside the home, as Homebrew's or the distro's was before #249."""
        shutil.copy2(self.root / "fake-uv/uv", self.bin / "uv")
        return self.bin / "uv"

    def env(self, home: Path | None = None) -> dict[str, str]:
        isolated = {name: str(self.root / "mise" / name.lower()) for name in MISE_DIRS}
        return {"PATH": os.pathsep.join((str(self.bin), str(self.tools), str(python_dir()))),
                "HOME": str(home or self.home), "FAKE_LOG": str(self.log), "FAKE_MISSING": self.missing, **isolated,
                **NO_NETWORK}

    def calls(self, prefix: str = "") -> list[str]:
        return [line for line in self.log.read_text().splitlines() if line.startswith(prefix)]

    def install(self, platform: Any, components: str, *, home: Path | None = None,
                extra: tuple[str, ...] = (), home_arg: Path | None = None,
                environ: dict[str, str] | None = None) -> tuple[int, str]:
        return self.main(platform, ["install", "--yes", "--home", str(home_arg or self.home), "--components", components,
                                    "--dependencies", "none", *extra], home=home, environ=environ)

    def main(self, platform: Any, argv: list[str], *, home: Path | None = None,
             environ: dict[str, str] | None = None) -> tuple[int, str]:
        output = io.StringIO()
        with mock.patch.dict(os.environ, {**self.env(home), **(environ or {})}, clear=True), \
                mock.patch("bootstrap_app.selection.detect_platform", return_value=platform), \
                mock.patch.object(bootstrap, "REPO_ROOT", ROOT), contextlib.redirect_stdout(output):
            try:
                code = bootstrap.main(argv)
            except (BootstrapError, OSError) as error:  # a failed install: exit 1, as installer/sync.py reports it
                code = 1
                print(f"bootstrap error: {error}")
        return code, output.getvalue()

    def record(self) -> dict[str, Any]:
        return json.loads((self.home / ".local/state/loomatic/installed.json").read_text())

    def rerun(self, platform: Any, output: str) -> tuple[int, str]:
        """Run the command the PENDING line prints (`cd <repo> && python3 installer/sync.py ...`) as printed."""
        line = output.strip().splitlines()[-1]
        command = line.partition("Then rerun: ")[2]
        directory, _, sync = command.partition(" && ")
        self.assertEqual(directory, f"cd {ROOT}", line)
        argv = shlex.split(sync)
        self.assertEqual(argv[:2], ["python3", "installer/sync.py"], line)
        return self.main(platform, argv[2:])

    @staticmethod
    def linux() -> LinuxPlatform:
        platform = LinuxPlatform()
        platform.key, platform.installer_priority = "linux", ("pacman",)
        return platform

    @staticmethod
    def macos() -> MacOSPlatform:
        platform = MacOSPlatform()
        platform.key, platform.installer_priority = "darwin", ("brew",)
        return platform

    def test_an_explicit_install_runs_mise_locked_and_uv_tools_for_the_selection_only(self) -> None:
        code, output = self.install(self.linux(), "lazydocker,posting,harlequin")
        self.assertEqual(code, 0, output[-3000:])
        # mise on PATH satisfies the distro mise entry: no package query, no sudo, no Homebrew. uv comes from mise (F12,
        # #249), before the uv tool installs that run on it.
        self.assertEqual(self.calls("pacman") + self.calls("sudo") + self.calls("brew"), [])
        self.assertEqual(self.calls("mise "), ["mise install --locked aqua:astral-sh/uv aqua:jesseduffield/lazydocker",
                                               "mise bin-paths aqua:astral-sh/uv",
                                               "mise bin-paths aqua:jesseduffield/lazydocker"])
        seen = self.calls("mise-env ")
        self.assertTrue(seen, "mise did not run")
        config, locked, data, cwd = seen[0].split()[1:]
        self.assertEqual((config, locked), (str(INSTALLER / "mise.toml"), "1"))
        self.assertEqual(data, self.env()["MISE_DATA_DIR"])  # this user's home: the caller's MISE_* directories
        self.assertFalse(Path(cwd).resolve().is_relative_to(ROOT), "mise ran where a project config could join")
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [
            f"uv tool install --no-progress --python 3.13 --exclude-newer {CUTOFF} --with harlequin-postgres==1.6.0 "
            "harlequin==2.18.0",
            f"uv tool install --no-progress --python 3.13 --exclude-newer {CUTOFF} posting==2.11.1"])
        # uv's tool environments and their links are the home's.
        self.assertEqual(set(self.calls("uv-env ")), {f"uv-env {self.home}/.local/share/uv/tools {self.home}/.local/bin"})
        link = self.home / ".local/bin/lazydocker"
        self.assertTrue(link.is_symlink(), "lazydocker is not linked into ~/.local/bin")
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertFalse((self.home / ".local/bin/LICENSE").exists())
        self.assertTrue((self.home / ".local/state/loomatic/lazydocker.installed").is_file())
        self.assertTrue((self.home / ".config/posting/config.yaml").is_file())

    def test_kubernetes_azure_installs_its_toolchain_from_mise_and_uv_tools(self) -> None:
        keys = PACKAGES["kubernetes-azure"]["mise"]
        for run in ("first", "repeat"):
            with self.subTest(run):
                self.log.write_text("")
                code, output = self.install(self.linux(), "kubernetes-azure")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("pacman") + self.calls("sudo") + self.calls("brew"), [])
                self.assertEqual(self.calls("mise "), [f"mise install --locked {' '.join(keys)}",
                                                       *(f"mise bin-paths {key}" for key in keys)])
                self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [
                    "uv tool install --no-progress --python 3.13 --exclude-newer 2026-12-09T00:00:00Z --with pip==26.3 "
                    "azure-cli==2.94.1"])
                for key in keys:
                    name = EXECUTABLES[key]
                    self.assertEqual(os.readlink(self.home / ".local/bin" / name),
                                     str(self.installs / name / version(MISE[key]) / name), key)
                self.assertFalse((self.home / ".local/bin/LICENSE").exists())
                self.assertTrue((self.home / ".local/state/loomatic/kubernetes-azure.installed").is_file())
                self.assertIn("kubernetes-azure", self.record()["components"])
                self.assertNotIn("Backing up", output)  # the repeat run replaces nothing

    def test_the_harness_clis_install_from_mise_and_replace_their_former_archive_links(self) -> None:
        # Rows 1, 4, 5 and 64: the claude, codex and antigravity components' CLIs, by component name, with the
        # agent-shell component they imply (its toolbelt) and Worktrunk, all from the package lists: no manifest
        # dependency. The former archive installs' links (Worktrunk's archive-release one too) move to the backup.
        keys = [*TOOLBELT_MISE, "http:antigravity-cli", WORKTRUNK, "aqua:anthropics/claude-code", "aqua:openai/codex"]
        links = {}
        for name, former in (("claude", ".local/share/claude-code/2.1.341/claude"),
                             ("codex", ".local/share/codex/0.177.1/bin/codex"),
                             ("agy", ".local/share/antigravity/1.5.28/antigravity"),
                             ("wt", ".local/share/worktrunk/0.84.0/worktrunk-x86_64-unknown-linux-musl/wt")):
            target = self.home / former
            target.parent.mkdir(parents=True)
            target.write_text("#!/bin/sh\n")
            target.chmod(0o755)
            links[name] = self.home / ".local/bin" / name
            links[name].parent.mkdir(parents=True, exist_ok=True)
            links[name].symlink_to(target)
        for run in ("first", "repeat"):
            with self.subTest(run):
                self.log.write_text("")
                code, output = self.install(self.linux(), "antigravity,claude,codex")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("pacman"), [TOOLBELT_PACMAN])
                self.assertEqual(self.calls("sudo") + self.calls("brew"), [])
                # herdr's go key (via-egress, a Go command since #308) is installed, never linked.
                self.assertEqual(self.calls("mise "), [f"mise install --locked go {' '.join(keys)}",
                                                       *(f"mise bin-paths {key}" for key in keys)])
                for key in keys:
                    name = EXECUTABLES[key]
                    self.assertEqual(os.readlink(self.home / ".local/bin" / name),
                                     str(self.installs / name / version(MISE[key]) / name), key)
                if run == "first":
                    # The former archive installs' links move to the run's backup; their directories stay.
                    for link in links.values():
                        self.assertIn(f"Backing up {link} to ", output)
                    self.assertEqual(sorted(os.readlink(path) for name in links for path in self.backups(name)),
                                     sorted(str(self.home / former) for former in (
                                         ".local/share/antigravity/1.5.28/antigravity",
                                         ".local/share/claude-code/2.1.341/claude",
                                         ".local/share/codex/0.177.1/bin/codex",
                                         ".local/share/worktrunk/0.84.0/worktrunk-x86_64-unknown-linux-musl/wt")))
                else:
                    self.assertNotIn("Backing up", output)  # the repeat run replaces nothing
        self.assertTrue({"agent-shell", "antigravity", "claude", "codex"} <= set(self.record()["components"]))
    def test_every_harness_brings_the_agent_toolbelt_from_the_package_lists(self) -> None:
        # Rows 29, 30, 32-34, 39, 65-70, 73 and 74: the agent-shell component every harness implies (claude here), its
        # tools from mise (#249) and coreutils from the distro check, yamllint from uv-tools.toml through the uv mise
        # just linked (not the system uv on PATH), Worktrunk from mise too; no manifest dependency, and a repeat run
        # replaces nothing.
        keys = [*TOOLBELT_MISE, "aqua:anthropics/claude-code", WORKTRUNK]
        system_uv = self.system_uv()
        for run in ("first", "repeat"):
            with self.subTest(run):
                self.log.write_text("")
                code, output = self.install(self.linux(), "claude")
                self.assertEqual(code, 0, output[-3000:])
                self.assertIn("Implied components: also installing agent-shell", output)
                # The system uv stays; pacman is asked only which package owns it (report_system_copies).
                self.assertEqual(self.calls("pacman"), [TOOLBELT_PACMAN, f"pacman -Qqo {system_uv}"])
                self.assertEqual(self.calls("sudo") + self.calls("brew"), [])
                self.assertEqual(self.calls("mise "), [f"mise install --locked go {' '.join(keys)}",
                                                       *(f"mise bin-paths {key}" for key in keys)])
                for key in TOOLBELT_MISE:
                    name = EXECUTABLES[key]
                    self.assertEqual(os.readlink(self.home / ".local/bin" / name),
                                     str(self.installs / name / version(MISE[key]) / name), key)
                self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [YAMLLINT])
                self.assertIn(f"{self.home}/.local/bin/uv tool install", output)  # the uv mise linked, not PATH's
                self.assertTrue((self.home / ".local/state/loomatic/agent-shell.installed").is_file())
                self.assertTrue({"agent-shell", "claude"} <= set(self.record()["components"]))
                if run == "repeat":
                    self.assertNotIn("Backing up", output)
        # pi, codex and antigravity imply it alike.
        manifest = load_manifest(INSTALLER / "manifest.toml")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=manifest, dry_run=True)
            for harness in IMPLIES:
                self.assertEqual(app.implied_components([harness]), [harness, "agent-shell"], harness)

    def test_a_system_copy_stays_behind_mises_link_and_the_log_names_its_removal(self) -> None:
        # #249: a Homebrew or distro copy of a tool that moved to mise is never removed; the install log names it, with
        # the command that would remove it (pacman's owner on Linux; Homebrew's formula from its Cellar path, or the
        # cask that put op outside the prefix, on macOS). A copy of the user's own under the home is no package's.
        def executable(path: Path) -> Path:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("#!/bin/sh\n")
            path.chmod(0o755)
            return path

        system = self.root / "usr/bin"
        for name in ("rg", "jq"):
            executable(system / name)
        own = executable(self.home / ".cargo/bin/fd")
        # Run by another user's home (HOME) for this one (--home): that user's own copies are no package's either.
        caller = self.root / "caller"
        callers = executable(caller / ".local/bin/fzf")
        # A link of the user's in a home reached through a symlink, to a file outside the homes: no package's either.
        outside = executable(self.root / "opt/yq")
        (self.home / "tools").mkdir()
        (self.home / "tools/yq").symlink_to(outside)
        (self.root / "home-link").symlink_to(self.home)
        linked = self.root / "home-link/tools"
        path = os.pathsep.join((self.env()["PATH"], str(system), str(own.parent), str(callers.parent), str(linked)))
        code, output = self.install(self.linux(), "agent-shell", home=caller, home_arg=self.home,
                                    environ={"PATH": path})
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("pacman -Qqo"), [f"pacman -Qqo {system}/rg", f"pacman -Qqo {system}/jq"])
        self.assertIn(f"rg: a system copy stays at {system}/rg (the installer never removes it; the zsh configuration "
                      "puts mise's ~/.local/bin/rg ahead of it on PATH); if nothing else of yours needs it, remove it "
                      "with: sudo pacman -Rs pkg-rg", output)
        self.assertIn("jq: a system copy stays at", output)
        self.assertNotIn(str(own), output)
        self.assertNotIn(str(callers), output)
        self.assertNotIn(f"{linked}/yq", output)
        self.assertEqual(self.calls("sudo"), [])
        self.assertTrue((system / "rg").is_file() and (system / "jq").is_file(), "a system copy was removed")
        # macOS: the brew on PATH is <prefix>/bin/brew, so this root is the prefix.
        self.log.write_text("")
        cellar = executable(self.root / "Cellar/ripgrep/15.2.0/bin/rg")
        (self.root / "homebrew-bin").mkdir()
        (self.root / "homebrew-bin/rg").symlink_to(cellar)
        (self.root / "Caskroom/1password-cli").mkdir(parents=True)
        op = executable(self.root / "usr/local/bin/op")
        path = os.pathsep.join((self.env()["PATH"], str(self.root / "homebrew-bin"), str(op.parent)))
        code, output = self.install(self.macos(), "agent-shell,1password-cli", environ={"PATH": path})
        self.assertEqual(code, 0, output[-3000:])
        self.assertIn(f"rg: a system copy stays at {self.root}/homebrew-bin/rg (the installer never removes it; the zsh "
                      "configuration puts mise's ~/.local/bin/rg ahead of it on PATH); if nothing else of yours needs "
                      "it, remove it with: brew uninstall ripgrep", output)
        self.assertIn(f"op: a system copy stays at {op} (the installer never removes it; the zsh configuration puts "
                      "mise's ~/.local/bin/op ahead of it on PATH); if nothing else of yours needs it, remove it with: "
                      "brew uninstall --cask 1password-cli", output)
        self.assertEqual(self.calls("pacman") + self.calls("brew uninstall"), [])
        self.assertTrue(op.is_file() and cellar.is_file(), "a Homebrew copy was removed")

    def test_macos_installs_the_agent_toolbelt_from_mise(self) -> None:
        # On macOS the toolbelt is mise's too (#249): the Brewfile brings only mise and coreutils (timeout), and mise
        # installs every toolbelt key with the harness CLI, at the same pins as on Linux.
        code, output = self.install(self.macos(), "claude")
        self.assertEqual(code, 0, output[-3000:])
        bundle = self.calls("brew bundle")
        self.assertEqual(len(bundle), 1, self.calls())
        log = self.log.read_text().splitlines()
        start = log.index(bundle[0]) + 1
        self.assertEqual(log[start:start + 2], ['brew "mise"', 'brew "coreutils"'])
        self.assertEqual(self.calls("mise install"),
                         [f"mise install --locked go {' '.join(TOOLBELT_MISE)} aqua:anthropics/claude-code {WORKTRUNK}"])
        # The pinned Go is the installer's build toolchain: not linked into ~/.local/bin (the go on PATH is yours).
        self.assertFalse(os.path.lexists(self.home / ".local/bin/go"))
        for key in TOOLBELT_MISE:
            name = EXECUTABLES[key]
            self.assertTrue((self.home / ".local/bin" / name).is_symlink(), key)

        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [YAMLLINT])
        self.assertEqual(self.calls("pacman") + self.calls("sudo"), [])
        self.assertTrue((self.home / ".local/state/loomatic/agent-shell.installed").is_file())

    def test_the_herdr_tui_and_the_rex_server_install_from_mise_on_linux(self) -> None:
        # An upgraded home: herdr's former archive link and the rex that `rex server install` wrote, with its systemd
        # unit. Both binaries come from mise --locked; the former copies move to the backup; the unit is untouched and
        # systemctl never runs; a repeat run replaces nothing.
        bin_dir = self.home / ".local/bin"
        former = self.home / ".local/share/herdr/0.9.5/herdr"
        former.parent.mkdir(parents=True)
        former.write_text("#!/bin/sh\necho 'herdr 0.9.5'\n")
        former.chmod(0o755)
        bin_dir.mkdir(parents=True)
        (bin_dir / "herdr").symlink_to(former)
        (bin_dir / "rex").write_text("#!/bin/sh\necho 'rex 1.0.1'\n")
        (bin_dir / "rex").chmod(0o755)
        unit = self.home / ".config/systemd/user/rex.service"
        unit.parent.mkdir(parents=True)
        unit.write_text("[Service]\nExecStart=%h/.local/bin/rex server run\n")
        before = unit.read_bytes()
        keys = ["github:herdrdev/herdr", "http:rex"]
        for run in ("first", "repeat"):
            with self.subTest(run):
                self.log.write_text("")
                code, output = self.install(self.linux(), "herdr,rex")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("pacman") + self.calls("sudo") + self.calls("brew") +
                                 self.calls("systemctl"), [])
                self.assertEqual(self.calls("mise "), [f"mise install --locked go {' '.join(keys)}",
                                                       *(f"mise bin-paths {key}" for key in keys)])
                self.assertEqual(os.readlink(bin_dir / "herdr"),
                                 str(self.installs / "herdr/github_herdrdev_herdr/herdr"))
                self.assertEqual(os.readlink(bin_dir / "rex"), str(self.installs / "rex/http_rex/rex"))
                self.assertEqual(unit.read_bytes(), before)
                self.assertTrue((self.home / ".config/herdr/config.toml").is_file())  # the herdr configuration syncs
                record = self.record()
                self.assertTrue({"herdr", "rex"} <= set(record["components"]), record)
                self.assertNotIn("dependencies", record)
                if run == "repeat":
                    self.assertNotIn("Backing up", output)
        backups = self.home / ".local/state/loomatic/backups"
        self.assertEqual(sorted(path.name for path in backups.rglob("*") if path.parent.name == "bin"),
                         ["herdr", "rex"])
        saved_rex = next(path for path in backups.rglob("rex") if path.parent.name == "bin")
        self.assertEqual(saved_rex.read_text(), "#!/bin/sh\necho 'rex 1.0.1'\n")
        self.assertTrue(former.is_file(), "the former herdr version directory was touched")

    def test_macos_installs_herdr_and_the_herdr_app_cask(self) -> None:
        # (The rex component's mise key is Linux-only: test_the_rex_server_and_the_rex_shim_never_share_a_platform.)
        code, output = self.install(self.macos(), "herdr,herdr-app")
        self.assertEqual(code, 0, output[-3000:])
        bundle = self.calls("brew bundle")
        self.assertEqual(len(bundle), 1, self.calls())
        log = self.log.read_text().splitlines()
        start = log.index(bundle[0]) + 1
        self.assertEqual(log[start:start + 2], ['brew "mise"', 'cask "herdr-app"'])
        # via-egress is a Go command (#308): the go key comes with the component.
        self.assertEqual(self.calls("mise install"), ["mise install --locked go github:herdrdev/herdr"])
        self.assertTrue((self.home / ".local/state/loomatic/herdr-app.installed").is_file())

    def test_herdr_app_installs_nothing_on_linux_where_herdr_core_is_a_manual_step(self) -> None:
        code, output = self.install(self.linux(), "herdr-app")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("mise") + self.calls("pacman") + self.calls("brew") + self.calls("sudo"), [])
        self.assertNotIn("herdr", self.log.read_text())
        for name in ("herdr-core", "hc"):
            self.assertFalse(os.path.lexists(self.home / ".local/bin" / name), name)
        self.assertTrue((self.home / ".local/state/loomatic/herdr-app.installed").is_file())

    def assert_antidote_linked(self, output: str) -> None:
        """The zsh component's antidote (#262): mise installed it and ~/.local/share/antidote points to that install,
        so the antidote check names nothing."""
        link = self.home / ".local/share/antidote"
        self.assertTrue(link.is_symlink(), output[-3000:])
        self.assertEqual(os.readlink(link), str(self.installs / "http-antidote/2.4.0"))
        self.assertNotIn("antidote (~/", output)

    def test_git_and_zsh_come_from_the_distro_check_on_linux_and_wait_pending(self) -> None:
        # Rows 20 and 21: the git and zsh components check their distro packages (never sudo, never a package
        # manager's install); a missing zsh ends the run pending with its sudo command, the zsh component unrecorded
        # until the rerun, and neither name is a manifest dependency any more. antidote, the zsh component's mise key
        # (#262), installs and links all the same (mise on PATH satisfies its distro entry), with the pinned Go that
        # git's forge-task builds with (#307).
        self.missing = "zsh"
        code, output = self.install(self.linux(), "git,zsh")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertEqual(self.calls("pacman"), ["pacman -T git zsh"])
        self.assertEqual(self.calls("sudo") + self.calls("brew"), [])
        self.assertEqual(self.calls("mise "), [f"mise install --locked go {ANTIDOTE_KEY}", f"mise where {ANTIDOTE_KEY}"])
        self.assert_antidote_linked(output)
        self.assertIn("PENDING (distro packages the installer never installs, it runs no sudo): sudo pacman -S --needed "
                      "zsh;", output)
        # Both are defaults: the rerun (an install without --components) selects them again.
        pending = [line for line in output.splitlines() if "PENDING" in line]
        self.assertEqual(len(pending), 1, output[-3000:])
        self.assertTrue(pending[0].endswith(f"Then rerun: cd {ROOT} && python3 installer/sync.py install --yes"),
                        pending[0])
        record = self.record()
        self.assertIn("git", record["components"])
        self.assertNotIn("zsh", record["components"])
        self.assertNotIn("dependencies", record)
        self.missing = ""
        code, output = self.install(self.linux(), "git,zsh")
        self.assertEqual(code, 0, output[-3000:])
        self.assertTrue({"git", "zsh"} <= set(self.record()["components"]))

    def test_macos_bundles_git_zsh_and_the_rex_app_cask_unless_the_snapshot_cask_is_there(self) -> None:
        # Rows 20, 21 and 41: git and zsh from the Brewfile, Rex.app from its cask (brew bundle adopts an existing app);
        # the rex component's mise key is Linux-only. A Homebrew with rex-app@snapshot, which conflicts with rex-app,
        # gets no rex-app line. mise (the zsh component's, for antidote: #262) from the Brewfile too.
        for run in ("stable", "snapshot"):
            with self.subTest(run):
                self.log.write_text("")
                if run == "snapshot":
                    (self.root / "Caskroom/rex-app@snapshot").mkdir(parents=True)  # under the fake brew's prefix
                code, output = self.install(self.macos(), "git,rex,zsh")
                self.assertEqual(code, 0, output[-3000:])
                bundle = self.calls("brew bundle")
                self.assertEqual(len(bundle), 1, self.calls())
                log = self.log.read_text().splitlines()
                start = log.index(bundle[0]) + 1
                # mise comes with git and rex now too (the go key of forge-task and rex-app-settings, Go commands
                # since #307 and #308), right after git's own line.
                lines = ['brew "git"', 'brew "mise"', *(['cask "rex-app"'] if run == "stable" else []), 'brew "zsh"']
                self.assertEqual(log[start:start + len(lines)], lines)
                self.assertEqual(log.count('cask "rex-app"'), int(run == "stable"))
                self.assertEqual(self.calls("pacman") + self.calls("sudo"), [])
                self.assertEqual(self.calls("mise "),
                                 [f"mise install --locked go {ANTIDOTE_KEY}", f"mise where {ANTIDOTE_KEY}"])
                self.assert_antidote_linked(output)
                self.assertEqual("Homebrew has rex-app@snapshot" in output, run == "snapshot", output[-3000:])
                self.assertTrue({"git", "rex", "zsh"} <= set(self.record()["components"]))

    def test_macos_rex_alone_with_the_snapshot_cask_drops_rex_app_from_the_brew_bundle(self) -> None:
        # The rex component alone on a Mac whose Homebrew has rex-app@snapshot: the snapshot cask drops rex-app, and
        # the brew bundle installs only mise (the go key's, for rex-app-settings, a Go command since #308).
        (self.root / "Caskroom/rex-app@snapshot").mkdir(parents=True)  # under the fake brew's prefix
        code, output = self.install(self.macos(), "rex")
        self.assertEqual(code, 0, output[-3000:])
        bundle = self.calls("brew bundle")
        self.assertEqual(len(bundle), 1, self.calls())
        log = self.log.read_text().splitlines()
        start = log.index(bundle[0]) + 1
        self.assertEqual(log[start], 'brew "mise"')
        self.assertNotIn('cask "rex-app"', log)
        self.assertIn("Homebrew has rex-app@snapshot", output)
        self.assertIn("rex", self.record()["components"])

    def test_macos_without_homebrew_stops_before_the_rex_app_cask_naming_brew_sh(self) -> None:
        # Rex.app's cask is a Brewfile line now (row 41): a Mac without Homebrew stops the explicit install, naming
        # https://brew.sh, before any configuration is written (the former cask dependency warned and went on).
        (self.bin / "brew").unlink()
        code, output = self.install(self.macos(), "rex")
        self.assertEqual(code, 1, output[-3000:])
        self.assertIn("bootstrap error: Homebrew is missing and the selection needs rex-app, mise from the installer's "
                      "Brewfile: install Homebrew (https://brew.sh", output)
        self.assertFalse((self.home / ".config/rex/init.lua").exists())

    def test_antidote_from_mise_is_linked_at_local_share_replacing_a_former_mise_link_and_backing_up_the_rest(
            self) -> None:
        # antidote (#262) has no executable: the zsh component's explicit install links ~/.local/share/antidote to
        # mise's install of it (`mise where`), never ~/.local/bin, and the check then names nothing. A link to another
        # mise version is replaced without a backup; anything else there (a directory or link of the user's) moves
        # into the run's backup.
        link = self.home / ".local/share/antidote"
        link.parent.mkdir(parents=True)
        mine = self.root / "my-antidote"
        mine.mkdir()
        for case, place, backed_up in (("none", None, False), ("current", "current", False),
                                       ("another mise version", self.installs / "http-antidote/2.3.0", False),
                                       ("a link of the user's", mine, True), ("a directory", "directory", True)):
            with self.subTest(case):
                self.log.write_text("")
                if link.is_symlink():
                    link.unlink()
                if place == "directory":
                    link.mkdir()
                    (link / "antidote.zsh").write_text("# mine\n")
                elif isinstance(place, Path):
                    link.symlink_to(place)
                elif place == "current":
                    link.symlink_to(self.installs / "http-antidote/2.4.0")
                code, output = self.install(self.linux(), "zsh")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("mise "), [f"mise install --locked {ANTIDOTE_KEY}",
                                                       f"mise where {ANTIDOTE_KEY}"])
                self.assert_antidote_linked(output)
                self.assertEqual(f"Backing up {link} to " in output, backed_up, output[-3000:])
                self.assertEqual(f"{ANTIDOTE_KEY}: linked {link}" in output, case != "current", output[-3000:])
        self.assertEqual(sorted(os.readlink(path) if path.is_symlink() else (path / "antidote.zsh").read_text()
                                for path in self.backups("antidote")), ["# mine\n", str(mine)])
        self.assertFalse(os.path.lexists(self.home / ".local/bin/antidote"))
        self.assertEqual(self.calls("mise bin-paths"), [])

    def test_antidote_is_linked_only_to_mises_pinned_install(self) -> None:
        # #262 review: `mise where http:antidote` is trusted only when it shows an absolute path without `..` that
        # resolves to exactly <installs>/<tool>/2.4.0 (installer/mise.toml's version) holding antidote.zsh as a regular
        # file; anything else leaves ~/.local/share/antidote as it is (no backup), logs why, and the check names it.
        link = self.home / ".local/share/antidote"
        link.parent.mkdir(parents=True)
        mine = self.root / "my-antidote"
        mine.mkdir()
        link.symlink_to(mine)  # replaced by each case's own, so one case's outcome never carries into the next
        pinned = self.installs / "http-antidote/2.4.0"
        outside = self.root / "outside"

        def antidote(directory: Path) -> str:
            directory.mkdir(parents=True, exist_ok=True)
            (directory / "antidote.zsh").write_text("# antidote\n")
            return str(directory)

        def escape() -> str:
            antidote(outside / "2.4.0")
            self.installs.mkdir(parents=True, exist_ok=True)
            (self.installs / "escape").symlink_to(outside)
            return str(self.installs / "escape/2.4.0")

        def linked_script() -> None:
            antidote(outside)
            pinned.mkdir(parents=True)
            (pinned / "antidote.zsh").symlink_to(outside / "antidote.zsh")

        cases: dict[str, Any] = {
            "another version": lambda: antidote(self.installs / "http-antidote/2.3.0"),
            "outside mise's installs": lambda: antidote(outside / "2.4.0"),
            "a path with ..": lambda: (antidote(self.installs / "http-antidote/2.3.0"),
                                       f"{self.installs}/http-antidote/2.3.0/../2.4.0")[1],
            "a link escaping the installs": escape,
            "the installs themselves": lambda: antidote(self.installs),
            "a tool's directory": lambda: antidote(self.installs / "2.4.0"),
            "deeper than a version": lambda: antidote(pinned / "2.4.0"),
            "a relative path": lambda: "http-antidote/2.4.0",
            "nothing": lambda: "",
            "antidote.zsh a link": linked_script,
        }
        for case, prepare in cases.items():
            with self.subTest(case):
                self.log.write_text("")
                link.unlink()
                link.symlink_to(mine)
                for directory in (self.installs, outside):
                    if directory.exists():
                        shutil.rmtree(directory)
                where = prepare()
                code, output = self.install(self.linux(), "zsh",
                                            environ={} if where is None else {"FAKE_ANTIDOTE_WHERE": where})
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("mise "), [f"mise install --locked {ANTIDOTE_KEY}",
                                                       f"mise where {ANTIDOTE_KEY}"])
                self.assertEqual(os.readlink(link), str(mine), output[-3000:])
                self.assertIn(f"{link} is left as it is: `mise where {ANTIDOTE_KEY}` shows ", output)
                self.assertNotIn(f"{ANTIDOTE_KEY}: linked", output)
                self.assertNotIn(f"Backing up {link}", output)
                self.assertIn("antidote (~/.local/share/antidote) does not point to mise's antidote 2.4.0", output)
        self.assertEqual(self.backups("antidote"), [])

    def test_replacing_the_antidote_link_never_leaves_it_absent(self) -> None:
        # #262 review: the new link is staged beside ~/.local/share/antidote and renamed over it, so a starting shell
        # never finds it missing, whether it replaces a link to another mise version or a link of the user's (backed
        # up as a copy first).
        link = self.home / ".local/share/antidote"
        link.parent.mkdir(parents=True)
        mine = self.root / "my-antidote"
        mine.mkdir()
        symlink_to = Path.symlink_to
        present: list[bool] = []

        def spy(path: Path, target: Any, target_is_directory: bool = False) -> None:
            if path.parent == link.parent:
                present.append(os.path.lexists(link))
            symlink_to(path, target, target_is_directory)

        for case, place in (("another mise version", self.installs / "http-antidote/2.3.0"), ("a link of the user's", mine)):
            with self.subTest(case):
                if os.path.lexists(link):
                    link.unlink()
                link.symlink_to(place)
                present.clear()
                with mock.patch.object(Path, "symlink_to", spy):
                    code, output = self.install(self.linux(), "zsh")
                self.assertEqual(code, 0, output[-3000:])
                self.assert_antidote_linked(output)
                self.assertEqual(present, [True], output[-3000:])
        self.assertEqual([os.readlink(path) for path in self.backups("antidote")], [str(mine)])
        self.assertEqual([path.name for path in link.parent.iterdir() if path.name.startswith(".antidote")], [])

    def test_a_dry_run_links_no_antidote(self) -> None:
        code, output = self.install(self.linux(), "zsh", extra=("--dry-run",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        self.assertIn(f"Would link {self.home / '.local/share/antidote'} to mise's install of {ANTIDOTE_KEY}", output)
        self.assertFalse(os.path.lexists(self.home / ".local/share/antidote"))

    def test_a_former_archive_link_moves_to_the_backup(self) -> None:
        former = self.home / ".local/share/lazydocker/0.25.2/lazydocker"
        former.parent.mkdir(parents=True)
        former.write_text("#!/bin/sh\n")
        former.chmod(0o755)
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        link.symlink_to(former)
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertIn(f"Backing up {link} to ", output)

    def backups(self, name: str) -> list[Path]:
        """The files called name in the run backups (bootstrap backup directories under the state directory)."""
        return [path for path in (self.home / ".local/state").rglob(name) if "backup" in str(path)]

    def test_a_users_own_file_moves_to_the_backup(self) -> None:
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        link.write_text("#!/bin/sh\necho mine\n")
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertIn(f"Backing up {link} to ", output)
        self.assertEqual([path.read_text() for path in self.backups("lazydocker")], ["#!/bin/sh\necho mine\n"])

    def test_a_dangling_former_archive_link_moves_to_the_backup(self) -> None:
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        link.symlink_to(self.home / ".local/share/lazydocker/0.25.2/lazydocker")  # its directory already deleted
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertIn(f"Backing up {link} to ", output)
        self.assertEqual([os.readlink(path) for path in self.backups("lazydocker")],
                         [str(self.home / ".local/share/lazydocker/0.25.2/lazydocker")])

    def test_a_link_to_another_mise_version_is_replaced_without_a_backup(self) -> None:
        # MISE_DATA_DIR reached through a symlinked parent too (macOS's /var and /private/var): still mise's.
        alias = self.root / "alias"
        alias.symlink_to(self.installs.parent)
        link = self.home / ".local/bin/lazydocker"
        link.parent.mkdir(parents=True)
        for case, installs, live in (("live", self.installs, True), ("dangling", self.installs, False),
                                     ("through a symlinked parent", alias / "installs", False)):
            with self.subTest(case):
                older = installs / "lazydocker/0.25.1/lazydocker"
                if live:
                    older.parent.mkdir(parents=True, exist_ok=True)
                    older.write_text("#!/bin/sh\n")
                link.unlink(missing_ok=True)
                link.symlink_to(older)
                code, output = self.install(self.linux(), "lazydocker")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(os.readlink(link), str(self.installs / "lazydocker/0.25.2/lazydocker"))
                self.assertNotIn("Backing up", output)
                if live:
                    shutil.rmtree(older.parent)
        self.assertEqual(self.backups("lazydocker"), [])

    def test_dangling_links_into_mise_installs_are_pruned_and_no_other_link(self) -> None:
        bin_dir = self.home / ".local/bin"
        bin_dir.mkdir(parents=True)
        alias = self.root / "alias"
        alias.symlink_to(self.installs.parent)
        live = self.installs / "other/1.0/other"
        live.parent.mkdir(parents=True)
        live.write_text("#!/bin/sh\n")
        links = {
            "gone": (self.installs / "gone/1.0/gone", False),  # a mise uninstall left it: pruned
            "gone-relative": (Path(os.path.relpath(self.installs / "gone/1.0/x", bin_dir)), False),
            "gone-aliased": (alias / "installs/gone/1.0/y", False),
            "other": (live, True),  # live: kept
            "elsewhere": (self.root / "elsewhere/missing", True),  # dangling, not mise's: kept
            "near-miss": (Path(f"{self.installs}-old/gone/1.0/gone"), True),  # beside installs, not under: kept
        }
        for name, (target, _) in links.items():
            (bin_dir / name).symlink_to(target)
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        for name, (target, kept) in links.items():
            self.assertEqual((bin_dir / name).is_symlink(), kept, name)
            if kept:
                self.assertEqual(os.readlink(bin_dir / name), str(target), name)
            else:
                self.assertIn(f"Removing {bin_dir / name}", output)
        self.assertTrue((bin_dir / "lazydocker").exists())
        self.assertEqual(self.backups("gone*") + self.backups("other") + self.backups("elsewhere"), [])

    def test_another_home_keeps_mise_state_under_it(self) -> None:
        other = self.root / "user"
        other.mkdir()
        code, output = self.install(self.linux(), "lazydocker", home=other)
        self.assertEqual(code, 0, output[-3000:])
        seen = self.calls("mise-env ")
        self.assertTrue(seen, "mise did not run")
        self.assertEqual(seen[0].split()[3], str(self.home / ".local/share/mise"))
        env = dict(line.split("=", 1) for line in Path(f"{self.log}.env").read_text().splitlines() if "=" in line)
        self.assertEqual(env["MISE_CACHE_DIR"], str(self.home / ".cache/mise"))
        self.assertEqual(env["MISE_STATE_DIR"], str(self.home / ".local/state/mise"))

    def test_the_same_home_through_a_symlink_is_this_users(self) -> None:
        alias = self.root / "home-alias"
        alias.symlink_to(self.home)
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker", home_arg=alias)
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertNotIn("--home", output.strip().splitlines()[-1])
        (self.bin / "mise").write_text(FAKE_MISE)
        (self.bin / "mise").chmod(0o755)
        code, output = self.install(self.linux(), "lazydocker", home_arg=alias)
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("mise-env ")[0].split()[3], self.env()["MISE_DATA_DIR"])

    def test_mise_reads_no_configuration_but_installer_mise_toml(self) -> None:
        inherited = {"MISE_CONFIG_FILE": str(self.root / "user-mise.toml"), "MISE_ENV": "work",
                     "MISE_OVERRIDE_CONFIG_FILENAMES": "custom.toml",
                     "MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES": ".custom-versions", "MISE_SETTINGS": "{}",
                     "MISE_SYSTEM_CONFIG_FILE": str(self.root / "etc-mise.toml"),
                     "MISE_CEILING_PATHS": str(self.root / "nowhere")}
        config_dir = Path(self.env()["MISE_CONFIG_DIR"])
        (config_dir / "conf.d").mkdir(parents=True)
        (config_dir / "conf.d/user.toml").write_text('[tools]\nnode = "latest"\n')
        system = Path(inherited["MISE_SYSTEM_CONFIG_FILE"])
        system.write_text('[tools]\nnode = "latest"\n')
        code, output = self.install(self.linux(), "lazydocker", environ=inherited)
        self.assertEqual(code, 0, output[-3000:])
        env = dict(line.split("=", 1) for line in Path(f"{self.log}.env").read_text().splitlines() if "=" in line)
        for name in ("MISE_CONFIG_FILE", "MISE_ENV", "MISE_OVERRIDE_CONFIG_FILENAMES",
                     "MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES", "MISE_SETTINGS"):
            self.assertNotIn(name, env)
        self.assertEqual(env["MISE_GLOBAL_CONFIG_FILE"], str(INSTALLER / "mise.toml"))
        # An empty configuration directory, no system file, and no config search above the run's scratch directory.
        scratch = Path(env["MISE_CEILING_PATHS"])
        self.assertNotEqual(scratch, Path(inherited["MISE_CEILING_PATHS"]))
        self.assertTrue(Path(env["PWD"]).is_relative_to(scratch), env["PWD"])
        self.assertTrue(Path(env["MISE_CONFIG_DIR"]).is_relative_to(scratch), env["MISE_CONFIG_DIR"])
        self.assertTrue(Path(env["MISE_SYSTEM_CONFIG_FILE"]).is_relative_to(scratch), env["MISE_SYSTEM_CONFIG_FILE"])
        self.assertEqual(Path(f"{self.log}.config-dir").read_text(), "")
        self.assertFalse(scratch.exists(), "the scratch directory outlived the run")

    def test_mise_in_local_bin_off_path_satisfies_the_distro_entry(self) -> None:
        # mise's own installer (https://mise.run) puts it in ~/.local/bin, not on PATH before ~/.zshenv is synced.
        local = self.home / ".local/bin/mise"
        local.parent.mkdir(parents=True)
        (self.bin / "mise").rename(local)
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("pacman"), [])
        self.assertEqual(self.calls("mise "), ["mise install --locked aqua:jesseduffield/lazydocker",
                                               "mise bin-paths aqua:jesseduffield/lazydocker"])
        self.assertTrue((self.home / ".local/bin/lazydocker").is_symlink())
        self.assertTrue(local.is_file() and not local.is_symlink())

    def test_a_missing_distro_package_is_named_with_its_command_and_the_run_is_pending(self) -> None:
        self.system_uv()
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker,posting")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertEqual(self.calls("pacman"), ["pacman -T mise"])
        self.assertEqual(self.calls("sudo"), [], "the installer ran sudo")
        # lazydocker and posting are no defaults: the rerun names them (and the run's own --dependencies), or they would
        # never install. posting waits too: its uv comes from mise on Linux (F12).
        self.assertEqual(output.strip().splitlines()[-1],
                         "[bootstrap] PENDING (distro packages the installer never installs, it runs no sudo): "
                         "sudo pacman -S --needed mise; everything else is synced. Then rerun: "
                         f"cd {ROOT} && python3 installer/sync.py install --yes --components lazydocker,posting "
                         "--dependencies none")
        self.assertIn("Not installing aqua:jesseduffield/lazydocker, aqua:astral-sh/uv now: mise is missing", output)
        # The rest ran: posting's configuration (and its uv tool, through the uv already on PATH).
        self.assertEqual(len([call for call in self.calls("uv ") if " tool install " in call]), 1)
        self.assertTrue((self.home / ".config/posting/config.yaml").is_file())
        # Their package step is pending: neither marked nor recorded as installed.
        marker = self.home / ".local/state/loomatic/lazydocker.installed"
        self.assertFalse(marker.exists(), "lazydocker is marked installed while its package step is pending")
        self.assertNotIn("lazydocker", self.record()["components"])
        self.assertNotIn("posting", self.record()["components"])
        self.assertFalse((self.home / ".local/bin/lazydocker").exists())
        # Once mise is there, the printed command installs, links, marks and records it.
        (self.bin / "mise").write_text(FAKE_MISE)
        (self.bin / "mise").chmod(0o755)
        self.missing = ""
        code, output = self.rerun(self.linux(), output)
        self.assertEqual(code, 0, output[-3000:])
        self.assertIn("mise install --locked aqua:jesseduffield/lazydocker aqua:astral-sh/uv", self.calls("mise "))
        self.assertEqual(os.readlink(self.home / ".local/bin/lazydocker"),
                         str(self.installs / "lazydocker/0.25.2/lazydocker"))
        self.assertTrue(marker.is_file())
        self.assertIn("lazydocker", self.record()["components"])
        self.assertIn("posting", self.record()["components"])

    def test_a_fresh_linux_home_without_mise_and_uv_is_pending_not_failed(self) -> None:
        # A fresh Linux host: neither mise nor uv. uv comes from mise there (F12), so the uv tools wait on mise too.
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "agent-shell,posting")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertNotIn("bootstrap error", output)
        self.assertEqual(self.calls("sudo") + self.calls("uv") + self.calls("mise"), [])
        self.assertEqual(output.strip().splitlines()[-1],
                         "[bootstrap] PENDING (distro packages the installer never installs, it runs no sudo): "
                         "sudo pacman -S --needed mise; everything else is synced. Then rerun: "
                         f"cd {ROOT} && python3 installer/sync.py install --yes --components agent-shell,posting "
                         "--dependencies none")
        self.assertIn("Not installing yamllint, posting now: uv is missing (pending above with mise)", output)
        # The configuration still synced; neither component is marked nor recorded while its packages are pending.
        self.assertTrue((self.home / ".config/posting/config.yaml").is_file())
        for name in ("agent-shell", "posting"):
            self.assertNotIn(name, self.record()["components"])
            self.assertFalse((self.home / f".local/state/loomatic/{name}.installed").exists(), name)

    def test_a_pending_component_the_home_already_has_stays_marked_and_recorded(self) -> None:
        marker = self.home / ".local/state/loomatic/lazydocker.installed"
        marker.parent.mkdir(parents=True)
        marker.write_text("lazydocker installed by loomatic bootstrap\n")
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertTrue(marker.is_file())
        self.assertIn("lazydocker", self.record()["components"])
        # An explicit install without --components would still not run its package step: the rerun names it.
        self.assertTrue(output.strip().endswith("install --yes --components lazydocker --dependencies none"),
                        output.strip().splitlines()[-1])

    def test_without_pacman_the_packages_are_named_for_the_users_package_manager(self) -> None:
        (self.bin / "mise").unlink()
        (self.bin / "pacman").unlink()
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        self.assertIn("PENDING (distro packages the installer never installs, it runs no sudo): install mise with "
                      "your distribution's package manager", output.strip().splitlines()[-1])
        self.assertEqual(self.calls("sudo"), [])

    def test_a_failing_pacman_query_stops_the_run(self) -> None:
        (self.bin / "mise").unlink()
        (self.bin / "pacman").write_text(FAKE + "echo 'error: database is locked' >&2\nexit 1\n")
        code, output = self.install(self.linux(), "lazydocker")
        self.assertEqual(code, 1, output[-3000:])
        self.assertIn("pacman -T mise failed (1): error: database is locked", output)
        self.assertFalse((self.home / ".local/state/loomatic/lazydocker.installed").exists())

    def test_macos_bundles_only_the_selected_brewfile_entries(self) -> None:
        code, output = self.install(self.macos(), "lazydocker")
        self.assertEqual(code, 0, output[-3000:])
        bundle = self.calls("brew bundle")
        self.assertEqual(len(bundle), 1, self.calls())
        self.assertRegex(bundle[0], r"^brew bundle install --no-upgrade --file=\S+/Brewfile$")
        log = self.log.read_text().splitlines()
        self.assertEqual(log[log.index(bundle[0]) + 1:log.index(bundle[0]) + 2], ['brew "mise"'])
        self.assertEqual(self.calls("pacman"), [])
        self.assertIn("mise install --locked aqua:jesseduffield/lazydocker", self.calls("mise "))

    def test_macos_bundles_only_the_selected_entries_of_both_brewfiles(self) -> None:
        # A fixture with entries in both Brewfiles, each claimed by its own component: one selected, one bundled.
        repo = self.root / "repo"
        (repo / "installer").mkdir(parents=True)
        for name in ("linux-packages.txt", "mise.toml", "mise.lock", "uv-tools.toml"):
            shutil.copy(INSTALLER / name, repo / "installer" / name)
        shutil.copytree(INSTALLER / ".mise", repo / "installer/.mise")
        # The real lists plus one fixture entry each (the other entries stay claimed by their components).
        (repo / "installer/Brewfile").write_text((INSTALLER / "Brewfile").read_text() + 'brew "fixture-core"\n')
        (repo / "installer/Brewfile.optional").write_text((INSTALLER / "Brewfile.optional").read_text()
                                                          + 'cask "fixture-optional"\n')
        manifest = load_manifest(INSTALLER / "manifest.toml")
        for name in ("fixture-core", "fixture-optional"):
            manifest["components"][name] = {**manifest["components"]["lazydocker"], "packages": {"brew": [name]}}
        lists = package_lists()
        self.assertEqual(lists.problems(lists.load(repo), manifest), [])
        for selected, line in (("fixture-optional", 'cask "fixture-optional"'), ("fixture-core", 'brew "fixture-core"')):
            with self.subTest(selected):
                self.log.write_text("")
                with mock.patch.dict(os.environ, self.env(), clear=True), \
                        mock.patch("bootstrap_app.selection.detect_platform", return_value=self.macos()), \
                        contextlib.redirect_stdout(io.StringIO()):
                    app = BootstrapApp(repo_root=repo, home=self.home, manifest=manifest, dry_run=False)
                    app.install_package_lists([selected, "ssh"])
                log = self.log.read_text().splitlines()
                self.assertRegex(log[0], r"^brew bundle install --no-upgrade --file=\S+/Brewfile$")
                self.assertEqual(log[1:], [line])  # the bundle's whole Brewfile, then no other call

    def test_the_language_servers_come_from_the_lists_for_nvim_and_lsp_extra_only(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        # The editor toolchain comes with nvim too (test_the_editor_toolchain_and_ruff_come_from_the_lists_with_nvim).
        for platform, distro_check in ((self.linux(), ["pacman -T base-devel make unzip tar curl"]), (self.macos(), [])):
            with self.subTest(platform.key):
                self.log.write_text("")
                with mock.patch.dict(os.environ, self.env(), clear=True), \
                        mock.patch("bootstrap_app.selection.detect_platform", return_value=platform), \
                        contextlib.redirect_stdout(io.StringIO()):
                    app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=manifest, dry_run=False)
                    app.install_package_lists(["ssh", "lsp-extra", "nvim"])
                self.assertEqual(self.calls("pacman"), distro_check)
                bundle = self.calls("brew bundle")
                self.assertEqual(len(bundle), int(platform.key == "darwin"), self.calls())
                if bundle:
                    log = self.log.read_text().splitlines()
                    start = log.index(bundle[0]) + 1
                    self.assertEqual(log[start:start + 5], ['brew "mise"', 'brew "make"', 'brew "unzip"', 'brew "gnu-tar"',
                                                            'brew "curl"'])
                # One locked install of both components' keys (node first, which the npm: keys run on, then go, which
                # gopls builds with; then lsp-extra's: components in name order), the editor's tools and uv (ruff's) on
                # both platforms (#249).
                self.assertEqual(self.calls("mise install"), ["mise install --locked " + " ".join(
                    [NODE, "go", *LSP_EXTRA_MISE, *EDITOR_MISE, *NVIM_MISE, "aqua:astral-sh/uv"])])
                self.assertEqual(self.calls("sudo"), [])
                for name in ("gopls", "terraform-ls", "postgres-language-server", "language-server", "taplo", "StyLua",
                             "basedpyright", "compose-language-service"):
                    self.assertTrue((self.home / ".local/bin" / name).is_symlink(), name)
        # lsp-rust is a manual step: nothing installs rust-analyzer.
        self.assertFalse((self.home / ".local/bin/rust-analyzer").exists())
        self.assertNotIn("rust", self.log.read_text())

    def test_the_editor_toolchain_and_ruff_come_from_the_lists_with_nvim(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        ruff = ["uv tool install --no-progress --python 3.13 --exclude-newer 2026-12-11T00:00:00Z ruff==0.17.7"]

        def package_step(platform: Any) -> tuple[BootstrapApp, str]:
            self.log.write_text("")
            output = io.StringIO()
            with mock.patch.dict(os.environ, self.env(), clear=True), \
                    mock.patch("bootstrap_app.selection.detect_platform", return_value=platform), \
                    contextlib.redirect_stdout(output):
                app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=manifest, dry_run=False)
                app.install_package_lists(["ssh", "nvim"])
                app.report_pending_packages()
            return app, output.getvalue()

        # Linux (rows 22-28): the distro check names make, unzip, tar, curl and base-devel for the C compiler; a missing
        # one is pending with its exact sudo command (exit 75 at the end of the run), never sudo. Neovim, the
        # tree-sitter CLI, lazygit, lua-language-server, marksman, ripgrep and fd come from mise (#249), linked into
        # ~/.local/bin. ruff (row 71) installs from uv-tools.toml.
        editor = f"mise install --locked {NODE} {' '.join(EDITOR_MISE)}"
        self.missing = "curl"
        app, output = package_step(self.linux())
        self.assertEqual(self.calls("pacman"), ["pacman -T base-devel make unzip tar curl"])
        self.assertEqual(self.calls("sudo") + self.calls("brew"), [])
        self.assertEqual((app.pending_packages, app.pending_components), (["curl"], ["nvim"]))
        self.assertIn("PENDING (distro packages the installer never installs, it runs no sudo): sudo pacman -S --needed "
                      "curl;", output)
        self.assertTrue(self.calls(editor), self.calls("mise install"))
        for name in ("nvim", "tree-sitter", "lazygit", "lua-language-server", "marksman", "rg", "fd"):
            self.assertTrue((self.home / ".local/bin" / name).is_symlink(), name)
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], ruff)
        for leftover in (".local/share/neovim", ".local/share/tree-sitter"):
            self.assertFalse((self.home / leftover).exists(), leftover)
        # macOS: one bundle from Brewfile.optional (make, unzip, tar, curl, mise) and the same mise keys; the C
        # compiler is the Xcode Command Line Tools, a manual step, so no entry names one.
        self.missing = ""
        app, output = package_step(self.macos())
        bundle = self.calls("brew bundle")
        self.assertEqual(len(bundle), 1, self.calls())
        log = self.log.read_text().splitlines()
        lines = [line for line in log[log.index(bundle[0]) + 1:] if line.startswith(("brew ", "cask "))]
        self.assertEqual(sorted(lines), sorted(f'brew "{name}"' for name in PACKAGES["nvim"]["brew"]))
        self.assertNotIn('brew "tree-sitter"', lines)
        self.assertTrue(self.calls(editor), self.calls("mise install"))
        self.assertEqual(self.calls("pacman") + self.calls("sudo"), [])
        self.assertEqual(app.pending_components, [])
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], ruff)

    def test_the_toolkit_installs_from_the_distro_check_and_mise(self) -> None:
        self.missing = "procps-ng"
        code, output = self.install(self.linux(), "toolkit")
        self.assertEqual(code, PENDING_EXIT, output[-3000:])
        # mise on PATH satisfies its entry: pacman checks the rest (no btop, #249), and the installer never runs sudo.
        self.assertEqual(self.calls("pacman"), ["pacman -T procps-ng tree pv"])
        self.assertEqual(self.calls("sudo") + self.calls("brew"), [])
        self.assertIn("sudo pacman -S --needed procps-ng;", output.strip().splitlines()[-1])
        # Its mise keys do not wait on the distro packages: gitleaks, bat, direnv and lazygit install from the lock.
        self.assertIn("mise install --locked aqua:gitleaks/gitleaks aqua:sharkdp/bat aqua:direnv/direnv "
                      "aqua:jesseduffield/lazygit aqua:astral-sh/uv", self.calls("mise "))
        self.assertFalse((self.home / ".local/state/loomatic/toolkit.installed").exists())

    def test_macos_bundles_the_toolkit_from_both_brewfiles(self) -> None:
        code, output = self.install(self.macos(), "toolkit")
        self.assertEqual(code, 0, output[-3000:])
        bundle = self.calls("brew bundle")
        self.assertEqual(len(bundle), 1, self.calls())
        log = self.log.read_text().splitlines()
        start = log.index(bundle[0]) + 1
        # bat, direnv and lazygit moved to mise and btop left with no package (#249); glances is a uv tool.
        self.assertEqual(log[start:start + 4], ['brew "mise"', 'brew "watch"', 'brew "tree"', 'brew "pv"'])
        self.assertIn("mise install --locked aqua:gitleaks/gitleaks aqua:sharkdp/bat aqua:direnv/direnv "
                      "aqua:jesseduffield/lazygit aqua:astral-sh/uv", self.calls("mise "))
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call],
                         ["uv tool install --no-progress --python 3.13 --exclude-newer 2026-12-06T00:00:00Z "
                          "glances==5.0.0"])
        self.assertTrue((self.home / ".local/state/loomatic/toolkit.installed").is_file())

    def test_a_retired_dependency_name_on_the_command_line_selects_its_component(self) -> None:
        errors = io.StringIO()
        with contextlib.redirect_stderr(errors):
            code, output = self.main(self.linux(), ["install", "--yes", "--home", str(self.home), "--components", "git",
                                                    "--dependencies", "dive,ty"])
        self.assertEqual(code, 0, output[-3000:])
        # go: git's forge-task (#307).
        self.assertIn("mise install --locked go aqua:wagoodman/dive aqua:astral-sh/uv", self.calls("mise "))
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call],
                         ["uv tool install --no-progress --python 3.13 --exclude-newer 2026-12-11T00:00:00Z ty==1.4.0"])
        for name in ("dive", "ty"):
            self.assertIn(f"[bootstrap] Deprecated: --dependencies: {name!r} is no longer a dependency: the package "
                          f"lists install it with the component {name}", errors.getvalue())
            self.assertIn(name, self.record()["components"])
        # A name no dependency, alias or retired entry has still fails closed.
        code, output = self.main(self.linux(), ["install", "--yes", "--home", str(self.home), "--dependencies",
                                                "no-such-tool"])
        self.assertEqual((code, output.strip()), (1, "bootstrap error: Unknown selection item: no-such-tool"))

    def test_a_former_alias_on_the_command_line_selects_its_carriers_and_says_to_drop_it(self) -> None:
        # base and full named only git and zsh at the end; both moved (rows 20 and 21), so neither is an alias any more.
        carriers = "agent-shell, git, herdr, nvim, toolkit, zsh"
        errors = io.StringIO()
        with contextlib.redirect_stderr(errors):
            code, output = self.main(self.linux(), ["install", "--yes", "--dry-run", "--home", str(self.home),
                                                    "--components", "git", "--dependencies", "base"])
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(errors.getvalue().splitlines(), [
            "[bootstrap] Deprecated: --dependencies: 'base' is no longer a dependency: the package lists install it "
            f"with the components {carriers} (docs/package-sources.md, \"Package sources\"), selected instead; name "
            f"{carriers} in --components and drop 'base'"])
        self.assertIn("Retired dependency names: also installing agent-shell, herdr, nvim, toolkit, zsh", output)

    def test_modes_that_add_no_component_name_the_install_command_for_retired_names(self) -> None:
        # doctor selects no component for a retired dependency name ([retired.dependencies]; deps install, deps
        # doctor and install --deps-only retired with the dependency engine, #239): the deprecation line says so and
        # names the install command, never "selected instead" or "also installing".
        home = str(self.home)
        modes = {
            "doctor checks no component for a --dependencies name": ["doctor", "--home", home, "--components", "git"],
        }
        for phrase, argv in modes.items():
            base = ["agent-shell", "git", "herdr", "nvim", "toolkit", "zsh"]
            for name, carriers in (("kubectl", ["kubernetes-azure"]), ("base", base)):
                with self.subTest(mode=phrase, name=name):
                    self.log.write_text("")
                    errors = io.StringIO()
                    with contextlib.redirect_stderr(errors):
                        code, output = self.main(self.linux(), [*argv, "--dependencies", name])
                    self.assertEqual(code, 0, errors.getvalue() + output[-3000:])
                    moved = "is no longer a dependency: the package lists install it"
                    selected = "so nothing is selected for it; install it with"
                    noun = "component" if len(carriers) == 1 else "components"
                    self.assertEqual(errors.getvalue().splitlines(), [
                        f"[bootstrap] Deprecated: --dependencies: {name!r} {moved} with the {noun} "
                        f"{', '.join(carriers)} (docs/package-sources.md, \"Package sources\"); {phrase}, {selected} "
                        f"installer/sync.py install --yes --components {','.join(carriers)}"])
                    self.assertNotIn("also installing", output)
                    for carrier in carriers:
                        self.assertNotIn(carrier, output + " ".join(self.calls()))
                        self.assertFalse((self.home / f".local/state/loomatic/{carrier}.installed").exists())

    def test_the_configuration_only_sync_runs_no_package_step(self) -> None:
        code, output = self.install(self.linux(), "lazydocker,posting,harlequin,kubernetes-azure,nvim,lsp-extra,herdr,"
                                    "rex,herdr-app", extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        skipped = [line for line in output.splitlines() if "package lists skipped" in line]
        self.assertEqual(skipped, ["[bootstrap] Configuration only: package lists skipped (brew bundle, the "
                                   "distro-package check, mise install --locked, uv tool install: mise, "
                                   "base-devel, make, unzip, tar, curl, aqua:astral-sh/uv, "
                                   "github:herdrdev/herdr, go, "
                                   "aqua:kubernetes/kubernetes/kubectl, aqua:helm/helm, "
                                   "aqua:Azure/kubelogin, aqua:derailed/k9s, aqua:stern/stern, aqua:argoproj/argo-cd, "
                                   "aqua:jesseduffield/lazydocker, "
                                   f"{', '.join([NODE, *LSP_EXTRA_MISE, *EDITOR_MISE, *NVIM_MISE])}, http:rex, harlequin, azure-cli, ruff, "
                                   "posting); "
                                   "an explicit "
                                   "install runs them: installer/sync.py install --yes"])
        # A dependencies-kind component the home does not have yet is neither marked nor recorded.
        for name in ("kubernetes-azure", "herdr-app"):
            self.assertFalse((self.home / f".local/state/loomatic/{name}.installed").exists(), name)
            self.assertNotIn(name, self.record()["components"])
        for name in ("herdr", "rex"):
            self.assertFalse(os.path.lexists(self.home / ".local/bin" / name), name)
        self.assertTrue((self.home / ".config/nvim/init.lua").is_file())  # nvim's configuration still syncs

    def test_the_configuration_only_sync_adds_no_implied_component_the_home_lacks(self) -> None:
        # docs/bootstrap.md, "Implied components": the harness syncs; agent-shell, which the home does not have,
        # installs nothing and is neither marked nor recorded, and the log says so.
        marker = self.home / ".local/state/loomatic/agent-shell.installed"
        code, output = self.install(self.linux(), "claude", extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        self.assertNotIn("also installing", output)
        self.assertIn("[bootstrap] Configuration only: implied components not installed: agent-shell; an explicit "
                      "install adds them: installer/sync.py install --yes", output)
        self.assertFalse(marker.exists())
        self.assertNotIn("agent-shell", self.record()["components"])
        self.assertIn("claude", self.record()["components"])
        # A home that has it keeps it, still with no package step.
        marker.write_text("agent-shell installed by loomatic bootstrap\n")
        code, output = self.install(self.linux(), "claude", extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        self.assertIn("[bootstrap] Implied components: also keeping agent-shell (the home has them)", output)
        self.assertNotIn("implied components not installed", output)
        self.assertTrue(marker.is_file())
        self.assertIn("agent-shell", self.record()["components"])

    def test_a_selection_without_package_lists_runs_no_package_step(self) -> None:
        code, output = self.install(self.linux(), "ssh")
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.calls("mise") + self.calls("pacman") + self.calls("brew"), [])
        self.assertEqual([call for call in self.calls("uv ") if " tool install " in call], [])

    def node_shim(self, kind: str, key: str, exports: str = "") -> str:
        """The managed shim the install writes for npm: key: mise's node, by resolved path, running the package's bin."""
        name, script = NPM_BINS[key]
        node = self.installs / "node" / version(MISE[NODE]) / "bin/node"
        cli = self.installs / key[4:].lstrip("@").replace("/", "-") / version(MISE[key]) / "node_modules" / key[4:] / script
        return f'{shim_header(kind)}{exports}exec {node} {cli} "$@"\n'

    def test_pi_and_the_playwright_cli_run_on_mises_node_by_resolved_path(self) -> None:
        # Rows 18, 19 and 37: Node from mise, installed first; Pi and the Playwright CLI from npm: keys, their
        # ~/.local/bin commands managed shims onto that node (never the PATH's, a project's or nvm's); node, npm and npx
        # linked into ~/.local/bin; Pi's extensions and its local packages' npm ci run with that node's npm first on PATH.
        node_dir = self.installs / "node" / version(MISE[NODE]) / "bin"
        pi_shim = self.node_shim("Pi", PI_KEY, "export PI_SKIP_VERSION_CHECK=1\n")
        browser_shim = self.node_shim("browser", PLAYWRIGHT_KEY)
        bin_dir = self.home / ".local/bin"
        bin_dir.mkdir(parents=True)
        # A hand-placed pi and the former npm --prefix ~/.local link of the Playwright CLI: both move to the backup.
        (bin_dir / "pi").write_text("#!/bin/sh\necho 1.9.1\n")
        former = self.home / ".local/lib/node_modules/@playwright/cli/playwright-cli.js"
        former.parent.mkdir(parents=True)
        former.write_text("// former\n")
        (bin_dir / "playwright-cli").symlink_to("../lib/node_modules/@playwright/cli/playwright-cli.js")
        keys = [NODE, "go", *TOOLBELT_MISE, PLAYWRIGHT_KEY, PI_KEY, WORKTRUNK]
        inodes: dict[str, int] = {}
        for run in ("first", "former managed shim", "repeat"):
            with self.subTest(run):
                self.log.write_text("")
                if run == "former managed shim":  # an earlier install's shim onto nvm's Node: rewritten in place
                    (bin_dir / "pi").write_text(f'{shim_header("Pi")}export PI_SKIP_VERSION_CHECK=1\n'
                                                f'exec {self.home}/.nvm/versions/node/v24.24.0/bin/node /old/cli.js "$@"\n')
                code, output = self.install(self.linux(), "pi,browser-debug")
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("mise install"), [f"mise install --locked {' '.join(keys)}"])
                self.assertEqual(self.calls("mise where"), [f"mise where {PLAYWRIGHT_KEY}", f"mise where {PI_KEY}"])
                self.assertEqual((bin_dir / "pi").read_text(), pi_shim)
                self.assertEqual((bin_dir / "playwright-cli").read_text(), browser_shim)
                self.assertFalse((bin_dir / "pi").is_symlink() or (bin_dir / "playwright-cli").is_symlink())
                for name in ("node", "npm", "npx"):
                    self.assertEqual(os.readlink(bin_dir / name), str(node_dir / name), name)
                path = f"PATH={node_dir}{os.pathsep}"
                self.assertTrue([line for line in output.splitlines()
                                 if f"$ env {path}" in line and f"{bin_dir}/pi install npm:" in line], output[-3000:])
                if run == "first":
                    self.assertEqual([path.read_text() for path in self.backups("pi")], ["#!/bin/sh\necho 1.9.1\n"])
                    self.assertEqual([os.readlink(path) for path in self.backups("playwright-cli")],
                                     ["../lib/node_modules/@playwright/cli/playwright-cli.js"])
                else:
                    self.assertEqual(len(self.backups("pi")), 1, run)  # our own shim is rewritten, never backed up
                    self.assertNotIn("Backing up", output)
                if run == "repeat":  # an equal shim is left alone, not written again, and the log says so
                    self.assertEqual({name: (bin_dir / name).stat().st_ino for name in inodes}, inodes)
                    self.assertNotIn("wrote the managed shims", output)
                    self.assertIn(f"{PI_KEY}: the managed shims pi are current in {bin_dir}", output)
                inodes = {name: (bin_dir / name).stat().st_ino for name in ("pi", "playwright-cli")}
                self.assertTrue((self.home / ".local/state/loomatic/browser-debug.installed").is_file())

    def test_a_link_into_mises_installs_becomes_the_shim_without_a_backup(self) -> None:
        # An earlier link of a mise version of the Playwright CLI (into MISE_DATA_DIR/installs, the way link_mise_tool
        # links other keys): replaced by the managed shim, not moved to the backup.
        earlier = self.installs / "npm-playwright-cli/0.1.24/bin/playwright-cli"
        earlier.parent.mkdir(parents=True)
        earlier.write_text("#!/bin/sh\n")
        link = self.home / ".local/bin/playwright-cli"
        link.parent.mkdir(parents=True)
        link.symlink_to(earlier)
        code, output = self.install(self.linux(), "browser-debug")
        self.assertEqual(code, 0, output[-3000:])
        self.assertFalse(link.is_symlink())
        self.assertEqual(link.read_text(), self.node_shim("browser", PLAYWRIGHT_KEY))
        self.assertEqual(self.backups("playwright-cli"), [])
        self.assertNotIn(f"Backing up {link}", output)

    def upgraded_node_home(self) -> None:
        """A home an earlier Loomatic installed Pi and the Playwright CLI into: nvm's Node, npm's ~/.local copies, the
        managed pi shim and the npm --prefix link running on them, and a record listing nvm and both CLIs."""
        nvm_node = self.home / ".nvm/versions/node/v24.24.0/bin/node"
        pi_cli = self.home / ".local/lib/node_modules/@earendil-works/pi-coding-agent/dist/cli.js"
        browser_cli = self.home / ".local/lib/node_modules/@playwright/cli/playwright-cli.js"
        for path in (nvm_node, pi_cli, browser_cli):
            path.parent.mkdir(parents=True)
            path.write_text("// former\n")
        bin_dir = self.home / ".local/bin"
        bin_dir.mkdir(parents=True, exist_ok=True)
        (bin_dir / "pi").write_text(f'{shim_header("Pi")}export PI_SKIP_VERSION_CHECK=1\nexec {nvm_node} {pi_cli} "$@"\n')
        (bin_dir / "playwright-cli").symlink_to("../lib/node_modules/@playwright/cli/playwright-cli.js")
        record = self.home / ".local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True, exist_ok=True)
        record.write_text(json.dumps({"format": 1, "components": ["browser-debug", "pi"],
                                      "dependencies": ["git", "nvm", "pi-coding-agent", "playwright-cli"]}))

    def test_the_nvm_notice_names_no_removal_the_shims_still_need(self) -> None:
        # #171 review: the post-merge configuration-only sync leaves ~/.local/bin/pi and playwright-cli on nvm's Node
        # and npm's copies and drops nvm from the record; its notice names the explicit install that moves them, never
        # a bare rm -rf of what they run on. That explicit install, the shims now on mise and the copies still there,
        # names the removal once; later runs, and a home without the copies, say nothing.
        self.upgraded_node_home()
        copies = "~/.nvm ~/.local/lib/node_modules/@earendil-works/pi-coding-agent ~/.local/lib/node_modules/@playwright/cli"

        def notices(output: str) -> list[str]:
            return [line for line in output.splitlines() if "no longer uses nvm" in line]

        for run in ("post-merge", "second post-merge"):
            with self.subTest(run):
                code, output = self.install(self.linux(), "pi,browser-debug", extra=("--skip-dependency-install",))
                self.assertEqual(code, 0, output[-3000:])
                self.assertEqual(self.calls("mise install"), [])
                self.assertNotIn("rm -rf", output)
                if run == "post-merge":
                    self.assertEqual(len(notices(output)), 1, output[-3000:])
                    self.assertIn("~/.local/bin/pi and ~/.local/bin/playwright-cli still run on ~/.nvm, ", notices(output)[0])
                    self.assertIn("(installer/sync.py install --yes --components pi,browser-debug); that install names "
                                  "how to remove them", notices(output)[0])
                else:
                    self.assertEqual(notices(output), [])
                self.assertNotIn("dependencies", self.record())
        for run in ("explicit install", "repeat"):
            with self.subTest(run):
                code, output = self.install(self.linux(), "pi,browser-debug")
                self.assertEqual(code, 0, output[-3000:])
                self.assertNotIn(str(self.home / ".nvm"), (self.home / ".local/bin/pi").read_text())
                expected = [f"[bootstrap] Loomatic no longer uses nvm or npm's ~/.local prefix (Node, Pi and the "
                            f"Playwright CLI come from mise) and never deletes them; if nothing else of yours uses "
                            f"them, remove them with: rm -rf {copies}"] if run == "explicit install" else []
                self.assertEqual(notices(output), expected, output[-3000:])
                self.assertTrue((self.home / ".nvm/versions/node/v24.24.0/bin/node").is_file())

    def test_a_home_without_the_former_node_copies_gets_no_nvm_notice(self) -> None:
        self.upgraded_node_home()
        for relative in (".nvm", ".local/lib/node_modules"):
            shutil.rmtree(self.home / relative)
        for run, extra in (("post-merge", ("--skip-dependency-install",)), ("explicit install", ())):
            with self.subTest(run):
                code, output = self.install(self.linux(), "pi,browser-debug", extra=extra)
                self.assertEqual(code, 0, output[-3000:])
                self.assertNotIn("no longer uses nvm", output)

    def test_one_command_on_the_former_copies_gets_a_singular_verb(self) -> None:
        # #200 re-review: only ~/.local/bin/pi runs on nvm's Node (no playwright-cli): "pi still runs on", not "run".
        self.upgraded_node_home()
        (self.home / ".local/bin/playwright-cli").unlink()
        code, output = self.install(self.linux(), "pi", extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        found = [line for line in output.splitlines() if "no longer uses nvm" in line]
        self.assertEqual(len(found), 1, output[-3000:])
        self.assertIn(", but ~/.local/bin/pi still runs on ~/.nvm, ", found[0])
        self.assertIn("keep them until an explicit install moves it onto mise's Node (installer/sync.py install --yes "
                      "--components pi); that install names how to remove them",
                      found[0])

    def test_a_shim_naming_the_former_copies_by_their_resolved_path_still_runs_on_them(self) -> None:
        # #200 re-review: the home is reached through a link (a linked home directory, macOS's /var -> /private/var)
        # and the earlier pi shim names nvm's node by its resolved path, which the linked spelling does not contain:
        # it still runs on the former copies, so the notice names the install that moves it and no removal.
        self.upgraded_node_home()
        (self.home / ".local/bin/playwright-cli").unlink()
        linked = self.root / "linked-home"
        linked.symlink_to(self.home)
        self.assertIn(f"exec {self.home}/.nvm/", (self.home / ".local/bin/pi").read_text())
        code, output = self.install(self.linux(), "pi", home_arg=linked, extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        found = [line for line in output.splitlines() if "no longer uses nvm" in line]
        self.assertEqual(len(found), 1, output[-3000:])
        self.assertIn(", but ~/.local/bin/pi still run", found[0])
        self.assertNotIn("rm -rf", output)

    def test_a_configuration_only_sync_names_the_install_before_the_removal(self) -> None:
        # #171 review: no command of ours runs on ~/.nvm here, but a configuration-only sync installs no mise Node: the
        # notice names the explicit install first and the removal only after it.
        (self.home / ".nvm").mkdir()
        record = self.home / ".local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "components": ["git"], "dependencies": ["nvm"]}))
        code, output = self.install(self.linux(), "git", extra=("--skip-dependency-install",))
        self.assertEqual(code, 0, output[-3000:])
        found = [line for line in output.splitlines() if "no longer uses nvm" in line]
        self.assertEqual(len(found), 1, output[-3000:])
        install, removal = found[0].find("installer/sync.py install --yes"), found[0].find("rm -rf ~/.nvm")
        self.assertTrue(0 <= install < removal, found)

    def test_a_dry_run_writes_no_node_shim(self) -> None:
        code, output = self.install(self.linux(), "browser-debug", extra=("--dry-run",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        # browser-session is a Go command (#308): the go key comes with the component.
        self.assertIn(f"/mise install --locked {NODE} go {PLAYWRIGHT_KEY}\n", output)
        self.assertIn(f"Would write the managed browser shims of {PLAYWRIGHT_KEY}", output)
        self.assertFalse((self.home / ".local/bin/playwright-cli").exists())

    def test_a_dry_run_runs_no_package_manager(self) -> None:
        (self.bin / "mise").unlink()
        self.missing = "mise"
        code, output = self.install(self.linux(), "lazydocker,posting", extra=("--dry-run",))
        self.assertEqual(code, 0, output[-3000:])
        self.assertEqual(self.log.read_text(), "")
        self.assertIn("$ mise install --locked aqua:jesseduffield/lazydocker", output)
        self.assertIn("Would check the distro packages mise (pacman -T)", output)


class RetiredDependencyNameTests(unittest.TestCase):
    """[retired.dependencies]: a former dependency name or alias in an overlay's [selection] dependencies selects the
    components that carry its packages now, with one deprecation line each; an unknown name still fails closed."""

    FORMER = ["full", "pandoc", "act", "psql", "redis-cli", "hadolint", "ty", "bash", "1password-cli", "dive"]

    def overlay(self, root: Path, dependencies: list[str]) -> Path:
        overlay = root / "overlay"
        overlay.mkdir(exist_ok=True)
        (overlay / OVERLAY_MANIFEST).write_text(f"format = 1\n[selection]\ndependencies = {json.dumps(dependencies)}\n")
        return overlay

    def test_an_overlay_naming_former_dependencies_loads_and_selects_their_components(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home = root / "home"
            home.mkdir()
            overlay = self.overlay(root, self.FORMER)
            plan = load_overlay(overlay, home, env={}, catalog=SelectionCatalog.of(manifest))
            # full, no alias any more (its last members, git and zsh, moved too), selects the agent toolbelt,
            # browser-debug, git, herdr, nvim, the toolkit and zsh; each opt-in tool its own component.
            # (Kept apart from the components the overlay lists, none here: a command-line list leaves them out.)
            self.assertEqual((plan.selection.components, plan.selection.retired_components),
                             ((), ("agent-shell", "browser-debug", "git", "herdr", "nvim", "toolkit", "zsh",
                                   *self.FORMER[1:])))
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=True)
            errors = io.StringIO()
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(errors):
                app.set_overlay(overlay, None)
                components = app.add_overlay_selection(["git"], components_given=False, dependencies_given=False)
            self.assertEqual(components, ["git", "agent-shell", "browser-debug", "herdr", "nvim", "toolkit", "zsh",
                                          *self.FORMER[1:]])
            # One deprecation line per former name, on stderr, naming the new spelling.
            notices = errors.getvalue().splitlines()
            self.assertEqual([line.split("'")[1] for line in notices], self.FORMER, notices)
            # full is no alias any more: the line names its carriers and says to drop it.
            self.assertEqual(notices[0], "[bootstrap] Deprecated: overlay: [selection] dependencies: 'full' is no longer "
                             "a dependency: the package lists install it with the components agent-shell, browser-debug, "
                             "git, herdr, nvim, toolkit, zsh (docs/package-sources.md, \"Package sources\"), selected instead; "
                             "name agent-shell, browser-debug, git, herdr, nvim, toolkit, zsh in [selection] components "
                             "and drop 'full'")
            self.assertIn("name pandoc in [selection] components and drop 'pandoc'", notices[1])

    def test_an_overlay_naming_the_former_toolbelt_loads_and_selects_agent_shell(self) -> None:
        # An owner's overlay written before the move: the former aliases (agent-checks, agent-search), single tools and
        # semgrep still load, each with one deprecation line, and select their carriers.
        manifest = load_manifest(INSTALLER / "manifest.toml")
        former = ["full", "agent-checks", "agent-search", "uv", "gh", "semgrep", "pandoc"]
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            plan = load_overlay(self.overlay(root, former), root, env={}, catalog=SelectionCatalog.of(manifest))
            self.assertEqual((plan.selection.components, plan.selection.retired_components),
                             ((), ("agent-shell", "browser-debug", "git", "herdr", "nvim", "toolkit", "zsh", "semgrep",
                                   "pandoc")))
            self.assertEqual([line.split("'")[1] for line in plan.selection.deprecations], former)
            self.assertIn("'uv' is no longer a dependency: the package lists install it with the component agent-shell",
                          plan.selection.deprecations[3])

    def test_an_overlay_naming_nvm_and_the_npm_clis_selects_their_carriers(self) -> None:
        # Node moved to mise (#171, 8a; F7): nvm (Pi's Node, the pi component's now), curl (nvim's, nvm its last other
        # reason), pi-coding-agent and playwright-cli (npm: keys of pi and browser-debug) still load, one line each.
        manifest = load_manifest(INSTALLER / "manifest.toml")
        former = ["nvm", "curl", "pi-coding-agent", "playwright-cli"]
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            plan = load_overlay(self.overlay(root, former), root, env={}, catalog=SelectionCatalog.of(manifest))
            self.assertEqual((plan.selection.components, plan.selection.retired_components),
                             ((), ("pi", "nvim", "browser-debug")))
            self.assertEqual([line.split("'")[1] for line in plan.selection.deprecations], former)
            self.assertIn("'playwright-cli' is no longer a dependency: the package lists install it with the component "
                          "browser-debug", plan.selection.deprecations[3])

    def test_a_full_overlay_selection_with_retired_names_still_loads(self) -> None:
        # A full overlay selection (#171): many components and former dependency names, full among them.
        manifest = load_manifest(INSTALLER / "manifest.toml")
        components = ["herdr-app", "colab-llm", "vast-llm", "azure-llm", "discord", "kubernetes-azure", "posting",
                      "lazydocker", "harlequin", "browser-debug", "semgrep", "nvim", "ssh"]
        dependencies = ["full", "semgrep", "lsp-go", "lsp-rust", "lsp-terraform", "lsp-sql", "lsp-tailwind", "pandoc",
                        "act", "psql", "redis-cli", "hadolint", "ty", "bash", "tfswitch", "1password-cli", "dive"]
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            overlay = root / "overlay"
            overlay.mkdir()
            (overlay / OVERLAY_MANIFEST).write_text(f"format = 1\n[selection]\ncomponents = {json.dumps(components)}\n"
                                                    f"dependencies = {json.dumps(dependencies)}\n")
            plan = load_overlay(overlay, root, env={}, catalog=SelectionCatalog.of(manifest))
            self.assertEqual(plan.selection.components, tuple(components))
            self.assertIn("browser-debug", plan.selection.retired_components)
            self.assertTrue({"git", "zsh"} <= set(plan.selection.retired_components))
            self.assertEqual(len(plan.selection.deprecations), len(dependencies))

    def test_an_unknown_or_removed_name_still_fails_closed(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        for name, expected in (("no-such-tool", "unknown 'no-such-tool'"), ("chafa", "'chafa' was removed from Loomatic")):
            with self.subTest(name), tempfile.TemporaryDirectory() as raw:
                root = Path(raw).resolve()
                overlay = self.overlay(root, ["dive", name])
                with self.assertRaises(BootstrapError) as raised:
                    load_overlay(overlay, root, env={}, catalog=SelectionCatalog.of(manifest))
                self.assertIn(expected, str(raised.exception))

    def test_tfswitch_is_retired_its_dependency_name_selects_nothing_and_its_component_name_fails_closed(self) -> None:
        # The runtime policy (#255): the tfswitch component is gone (Terraform comes from a project's mise files). An
        # overlay's former dependency name tfswitch still loads, selecting nothing, with one line saying to drop it;
        # the component name fails closed, naming its "Retired" section.
        manifest = load_manifest(INSTALLER / "manifest.toml")
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            plan = load_overlay(self.overlay(root, ["dive", "tfswitch"]), root, env={},
                                catalog=SelectionCatalog.of(manifest))
            self.assertEqual((plan.selection.components, plan.selection.retired_components), ((), ("dive",)))
            self.assertEqual(plan.selection.deprecations[1],
                             "overlay: [selection] dependencies: 'tfswitch' is no longer a dependency: it is a "
                             "documented manual step now (docs/package-sources.md, \"Package sources\"), so nothing is "
                             "selected for it; drop it")
            overlay = root / "overlay"
            (overlay / OVERLAY_MANIFEST).write_text('format = 1\n[selection]\ncomponents = ["dive", "tfswitch"]\n')
            with self.assertRaises(BootstrapError) as raised:
                load_overlay(overlay, root, env={}, catalog=SelectionCatalog.of(manifest))
            self.assertIn("[selection] components: 'tfswitch' was removed from Loomatic (docs/cleanup.md, "
                          "\"Retired: tfswitch\"); drop it from the overlay selection", str(raised.exception))

    def test_a_home_that_installed_the_former_dependencies_has_their_component(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        toolkit = ["bat", "btop", "watch", "direnv", "tree", "pv", "gitleaks", "lazygit"]
        toolbelt = ["uv", "yq", "shellcheck", "shfmt", "actionlint", "ast-grep", "glab", "ripgrep", "fd", "fzf", "jq",
                    "gh", "timeout", "yamllint"]
        for dependencies, expected in ((toolkit + ["dive", "git"], ["toolkit", "dive"]),
                                       # The former agent toolbelt and semgrep, as every harness install recorded them.
                                       (toolbelt + ["semgrep", "git"], ["agent-shell", "semgrep"]),
                                       # lazygit alone (nvim's) is not the toolkit.
                                       (["lazygit", "git"], [])):
            with self.subTest(dependencies), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                record = home / ".local/state/loomatic/installed.json"
                record.parent.mkdir(parents=True)
                record.write_text(json.dumps({"format": 1, "components": ["git"], "dependencies": dependencies}))
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=True)
                self.assertEqual(app.installed_opt_in_components(), expected)

    def test_the_manifest_refuses_an_inconsistent_retired_entry(self) -> None:
        # A current dependency or alias under a retired name cannot happen any more: the tables are refused whole (#239).
        for entries, problem in (({"gone": ["no-such-component"]}, "retired.dependencies.gone"),):
            with self.subTest(entries):
                manifest = load_manifest(INSTALLER / "manifest.toml")
                manifest.setdefault("retired", {}).setdefault("dependencies", {}).update(entries)
                self.assertTrue(any(issue.startswith(problem) for issue in validate_manifest(manifest)),
                                validate_manifest(manifest))
        manifest = load_manifest(INSTALLER / "manifest.toml")
        manifest.get("retired", {}).get("dependencies", {}).pop("dive", None)  # dive adopts a name nothing maps to it
        self.assertTrue(any(issue.startswith("components.dive.adopts_dependencies") for issue in validate_manifest(manifest)))


class PackageSelectionTests(unittest.TestCase):
    def test_entries_follow_the_platform(self) -> None:
        manifest = load_manifest(INSTALLER / "manifest.toml")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=manifest, dry_run=True)
            self.assertTrue(hasattr(app, "package_selection"), "the installer has no package-list selection")
            for platform, expected in (
                    # uv for the uv tools: mise's on both platforms (F12, #249), mise itself the distro's or the
                    # Brewfile's.
                    ("linux", {"brew": [], "distro": ["mise"], "mise": ["aqua:astral-sh/uv",
                                                                       "aqua:jesseduffield/lazydocker"],
                               "uv": ["harlequin", "posting"]}),
                    ("darwin", {"brew": ["mise"], "distro": [], "mise": ["aqua:astral-sh/uv",
                                                                        "aqua:jesseduffield/lazydocker"],
                                "uv": ["harlequin", "posting"]})):
                app.platform.key = platform
                self.assertEqual(app.package_selection(["posting", "lazydocker", "harlequin", "ssh"]), expected)
            # Each list's entries once, by component name: kubernetes-azure's mise keys and mise itself.
            app.platform.key = "darwin"
            self.assertEqual(app.package_selection(["lazydocker", "kubernetes-azure"]),
                             {"brew": ["mise"], "distro": [], "uv": ["azure-cli"],
                              "mise": [*PACKAGES["kubernetes-azure"]["mise"], "aqua:jesseduffield/lazydocker"]})
            self.assertEqual(app.package_selection(["ssh"]), {"brew": [], "distro": [], "mise": [], "uv": []})
            # git and zsh (rows 20 and 21): the Brewfile's on macOS, the distro's on Linux; antidote (row 38, the zsh
            # component's) from mise on both (#262). git's go sync root (forge-task, #307) implies the pinned Go and
            # mise, right after git's own entries.
            self.assertEqual(app.package_selection(["git", "zsh"]), {"brew": ["git", "mise", "zsh"], "distro": [],
                                                                     "mise": ["go", ANTIDOTE_KEY], "uv": []})
            app.platform.key = "linux"
            self.assertEqual(app.package_selection(["git", "zsh"]), {"brew": [], "distro": ["git", "mise", "zsh"],
                                                                     "mise": ["go", ANTIDOTE_KEY], "uv": []})



# Moved unchanged from test_package_batching.py when the package-manager installer it shared that file with retired
# (#171, 8d): brew bundle runs through the runner too.
class BrewNoAskTests(unittest.TestCase):
    """Homebrew 7 asks before installing unless HOMEBREW_NO_ASK is set; the runner sets it for brew only."""

    def run_env(self, command: list[str], env: dict[str, str] | None) -> object:
        with patch("runner.subprocess.run",
                   return_value=subprocess.CompletedProcess(command, 0, "", "")) as run, redirect_stdout(io.StringIO()):
            Runner(dry_run=False).run(command, env=env)
        return run.call_args.kwargs["env"]

    def test_brew_gets_no_ask(self) -> None:
        for command in (["brew", "install", "redis"], ["/opt/homebrew/bin/brew", "install", "--cask", "x"]):
            env = self.run_env(command, None)
            assert env["HOMEBREW_NO_ASK"] == "1"
            assert env["PATH"] == os.environ["PATH"]

    def test_caller_env_is_kept(self) -> None:
        assert self.run_env(["brew", "install", "x"], {"PATH": "/bin", "A": "b"}) == {
            "PATH": "/bin", "A": "b", "HOMEBREW_NO_ASK": "1"}

    def test_other_commands_unchanged(self) -> None:
        assert self.run_env(["yay", "-S", "x"], None) is None
        assert self.run_env(["git", "status"], {"A": "b"}) == {"A": "b"}


if __name__ == "__main__":
    unittest.main()
