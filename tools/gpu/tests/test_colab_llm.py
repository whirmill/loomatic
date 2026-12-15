#!/usr/bin/env python3
"""Hermetic Colab integration checks: no network, real credentials or paid resources."""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

sys.dont_write_bytecode = True  # importing the source modules below must not dirty the checkout

from bootstrap import BootstrapApp, BootstrapError
import colab_llm
from colab_profiles import configuration_lock, load_profiles, merge_models, provider
from harness_config import HOOK_PYTHON, bootstrap_python
import bytecode_snapshot

REPO = Path(__file__).resolve().parents[3]
MANIFEST = tomllib.loads((REPO / "config/bootstrap.toml").read_text())


class ColabTests(unittest.TestCase):
    def tearDown(self) -> None:
        # What this test wrote, not what an ordinary run (a bootstrap install) left before it.
        self.assertEqual(bytecode_snapshot.written(self.bytecode, REPO / "tools/gpu/providers/colab/lib"), [],
                         "Colab tests must not write bytecode into the checkout")

    def setUp(self) -> None:
        self.bytecode = bytecode_snapshot.snapshot(REPO / "tools/gpu/providers/colab/lib")
        temporary = tempfile.TemporaryDirectory(prefix="colab-tests-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.home = self.root / "home with spaces"
        self.home.mkdir()
        self.agent = self.home / ".pi/agent"
        self.env = patch.dict(os.environ, {"HOME": str(self.home), "PI_CODING_AGENT_DIR": "", "COLAB_LLM_PORT": "18000", "COLAB_LLM_SESSION": "llm", "COLAB_BIN": ""})
        self.env.start()
        self.addCleanup(self.env.stop)

    def app(self, *, repo: Path = REPO, dry: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=repo, home=self.home, manifest=MANIFEST, dry_run=dry)

    def install(self, *, app: BootstrapApp | None = None) -> None:
        # Fail if the file-only component attempts any dependency/network/auth command.
        with contextlib.redirect_stdout(io.StringIO()), patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            (app or self.app()).apply_install(components=["colab-llm"], dependencies=[], skip_dependency_install=True, deps_only=False)

    def snapshot(self) -> dict[str, bytes]:
        return {str(p.relative_to(self.home)): p.read_bytes() for p in self.home.rglob("*") if p.is_file()}

    def seed(self, name: str, value: bytes) -> Path:
        path = self.agent / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(value)
        return path

    def fake(self, name: str, body: str) -> Path:
        path = self.home / ".local/bin" / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("#!/usr/bin/env bash\n" + body + "\n")
        path.chmod(0o755)
        return path

    def run_cli(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([str(self.home / ".local/bin/colab-llm"), *args], text=True, capture_output=True, env=os.environ.copy(), timeout=10)

    def test_default_ssh_socket_fits_macos_temporary_listener(self) -> None:
        config = (REPO / "tools/gpu/providers/colab/ssh_config").read_text()
        line = next(line for line in config.splitlines() if line.strip().startswith("ControlPath "))
        template = shlex.split(line)[1]
        path = template.replace("%d", "/Users/example").replace("%n", "llm").replace("%C", "a" * 40)
        # OpenSSH appends a dot + 16 random bytes while creating its master socket.
        self.assertLess(len(path.encode()) + 17 + 1, 104)
        self.assertIn("/colab-llm/ssh/cm-", path)

    def test_opt_in_only(self) -> None:
        for platform in ("darwin", "linux", "default"):
            self.assertNotIn("colab-llm", MANIFEST["defaults"]["components"][platform])

    def former_install(self) -> dict[str, Path]:
        """A home as the kit left it under its former name: installed, then every directory at its colab-qwen name,
        the launcher pointing there (and its receipt saying so), a private key and the former marker."""
        self.install()
        share, state, config = (self.home / ".local/share/colab-llm", self.home / ".local/state/colab-llm",
                                self.home / ".config/colab-llm")
        key = state / "ssh/id_ed25519"
        key.parent.mkdir(parents=True, mode=0o700)
        state.chmod(0o700)
        key.write_text("not-a-key-test-fixture")
        key.chmod(0o600)
        launcher = self.home / ".local/bin/colab-llm"
        old = launcher.read_text().replace("/.local/share/colab-llm/", "/.local/share/colab-qwen/")
        launcher.write_text(old)
        receipt = share / ".loomatic-managed.json"
        data = json.loads(receipt.read_text())
        data["files"]["launcher"] = hashlib.sha256(old.encode()).hexdigest()
        receipt.write_text(json.dumps(data))
        for path in (share, state, config):
            path.rename(path.with_name("colab-qwen"))
        loomatic = self.home / ".local/state/loomatic"
        (loomatic / "colab-llm.installed").unlink()
        (loomatic / "colab-qwen.installed").write_text("colab-qwen installed by loomatic bootstrap\n")
        return {"key": state.with_name("colab-qwen") / "ssh/id_ed25519", "launcher": launcher}

    def test_the_former_colab_qwen_directories_move_once_with_their_key(self) -> None:
        former = self.former_install()
        inode = former["key"].stat().st_ino
        app = self.app()
        self.assertIn("colab-llm", app.installed_opt_in_components())  # by its former marker
        output = io.StringIO()
        with contextlib.redirect_stdout(output), \
                patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            app.apply_install(components=["colab-llm"], dependencies=[], skip_dependency_install=True, deps_only=False)
        for name in (".local/share/colab-qwen", ".local/state/colab-qwen", ".config/colab-qwen"):
            self.assertFalse(os.path.lexists(self.home / name), name)
            self.assertIn(f"Moving {self.home / name}", output.getvalue())
        key = self.home / ".local/state/colab-llm/ssh/id_ed25519"
        # Renamed, not copied: the same file, its mode and its directory's.
        self.assertEqual((key.stat().st_ino, key.read_text()), (inode, "not-a-key-test-fixture"))
        self.assertEqual((key.stat().st_mode & 0o777, key.parents[1].stat().st_mode & 0o777), (0o600, 0o700))
        self.assertIn("/.local/share/colab-llm/colab-llm", former["launcher"].read_text())
        self.assertTrue((self.home / ".config/colab-llm/profiles.json").exists())
        loomatic = self.home / ".local/state/loomatic"
        self.assertTrue((loomatic / "colab-llm.installed").exists())
        self.assertFalse((loomatic / "colab-qwen.installed").exists(), "the former marker is retired")
        self.assertEqual(list((loomatic / "backups").glob("*/.local/state/loomatic/colab-qwen.installed")).__len__(), 1)

    def test_the_move_refuses_both_names_a_live_job_and_a_dry_run_moves_nothing(self) -> None:
        former = self.former_install()
        state = former["key"].parents[1]

        def sync(*, dry: bool = False) -> str:
            output = io.StringIO()
            with contextlib.redirect_stdout(output), patch("subprocess.run", side_effect=AssertionError("external")):
                self.app(dry=dry).apply_install(components=["colab-llm"], dependencies=[], skip_dependency_install=True,
                                                deps_only=False)
            return output.getvalue()

        self.assertIn(f"Would move {state}", sync(dry=True))
        self.assertTrue(state.is_dir())
        (state / "job-llm.json").write_text("{}")
        with self.assertRaisesRegex(BootstrapError, "stop the Colab job"):
            sync()
        (state / "job-llm.json").unlink()
        (self.home / ".local/state/colab-llm").mkdir()
        with self.assertRaisesRegex(BootstrapError, "Both .* exist"):
            sync()
        self.assertEqual(former["key"].read_text(), "not-a-key-test-fixture")
        self.assertFalse((self.home / ".local/share/colab-llm").exists(), "a refusal moved something")

    def test_the_install_record_maps_the_former_name(self) -> None:
        record = self.home / ".local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "commit": None, "components": ["colab-qwen", "zsh"], "dependencies": []}))
        app = self.app()
        self.assertIn("colab-llm", app.installed_opt_in_components())
        with contextlib.redirect_stdout(io.StringIO()):
            app.write_install_record(components=["git"], dependencies=[], advance=False)
        self.assertEqual(json.loads(record.read_text())["components"], ["colab-llm", "git", "zsh"])

    def test_repeat_preserves_local_and_never_reads_auth(self) -> None:
        protected = {"auth.json": b"opaque-fixture", "extensions/local.ts": b"// local", "sessions/example": b"session", "trust.json": b"trust"}
        for name, value in protected.items(): self.seed(name, value)
        self.seed("settings.json", b'{"defaultProvider":"personal"}')
        models = {"local": True, "providers": {"personal": {"apiKey": "fixture-only", "models": [{"id": "personal"}]}, "colab": {"baseUrl": "http://custom.invalid/v1", "apiKey": "fixture-only", "headers": {"X-Local": "yes"}, "models": [{"id": "qwen3.8-27b-swift-a100", "contextWindow": 42, "samplingParams": {"top_k": 99}}, {"id": "my-profile"}]}}}
        self.seed("models.json", json.dumps(models).encode())
        self.install()
        merged = json.loads((self.agent / "models.json").read_text())
        self.assertEqual(merged["providers"]["personal"], models["providers"]["personal"])
        c = merged["providers"]["colab"]
        self.assertEqual(c["baseUrl"], "http://custom.invalid/v1")
        self.assertEqual(c["apiKey"], "fixture-only")
        self.assertEqual(c["models"][0]["contextWindow"], 42)
        self.assertEqual(c["models"][0]["samplingParams"]["top_k"], 99)
        for name, value in protected.items(): self.assertEqual((self.agent / name).read_bytes(), value)
        before = self.snapshot()
        stats = {p: (self.home / p).stat().st_mtime_ns for p in before}
        self.install()
        self.assertEqual(before, self.snapshot())
        self.assertEqual(stats, {p: (self.home / p).stat().st_mtime_ns for p in before})
        self.assertFalse((self.home / ".local/state/colab-llm").exists())
        self.assertFalse((self.home / "colab-llm").exists() or (self.home / "colab-qwen").exists())
        # The component copies its files; the only link is the hooks' interpreter every install records.
        self.assertEqual(sorted(p for p in self.home.rglob("*") if p.is_symlink()), [self.home / HOOK_PYTHON])
        self.assertEqual(os.readlink(self.home / HOOK_PYTHON), bootstrap_python())
        self.assertEqual((self.agent / "models.json").stat().st_mode & 0o777, 0o600)

    def test_custom_agent_outside_home_and_rollback(self) -> None:
        custom = self.root / "custom-agent"
        with patch.dict(os.environ, {"PI_CODING_AGENT_DIR": str(custom)}):
            app = self.app()
            # Inject a failure after writes: the enclosing bootstrap journal restores external Pi files too.
            original = app.ensure_local_templates
            app.ensure_local_templates = lambda _: (_ for _ in ()).throw(OSError("injected"))
            with self.assertRaisesRegex(OSError, "injected"): self.install(app=app)
            self.assertFalse((custom / "models.json").exists())
            self.assertFalse(self.snapshot())
            app.ensure_local_templates = original
            self.install(app=app)
            self.assertTrue((custom / "models.json").exists())
            self.assertFalse((self.agent / "models.json").exists())

    def test_dry_run_no_writes(self) -> None:
        self.install(app=self.app(dry=True))
        self.assertEqual(self.snapshot(), {})

    def test_changed_plan_and_competing_writer_are_preserved(self) -> None:
        writes = colab_llm.plan(REPO, self.home)
        self.seed("models.json", b'{"providers":{"personal":{"models":[{"id":"fixture"}]}}}')
        before = self.snapshot()
        with self.assertRaisesRegex(ValueError, "changed since planning"):
            colab_llm.apply(writes)
        self.assertEqual(self.snapshot(), before)
        (self.agent / "models.json").unlink()
        writes = colab_llm.plan(REPO, self.home)
        prompt = self.home / ".config/colab-llm/system-append.md"
        prompt.parent.mkdir(parents=True)
        prompt.write_text("concurrent personal prompt")
        before = self.snapshot()
        with self.assertRaisesRegex(ValueError, "changed since planning"):
            colab_llm.apply(writes)
        self.assertEqual(self.snapshot(), before)
        with configuration_lock([self.agent]):
            with self.assertRaisesRegex(BootstrapError, "writer is active"):
                self.install()
        self.assertEqual(self.snapshot(), before)

    def test_rollback_preserves_intervening_external_edit(self) -> None:
        app = self.app()
        replacement = b'{"providers":{"personal":{"models":[{"id":"external-fixture"}]}}}'
        def external_edit_then_fail(_: set[str]) -> None:
            (self.agent / "models.json").write_bytes(replacement)
            raise OSError("injected concurrent edit")
        app.ensure_local_templates = external_edit_then_fail
        with self.assertRaisesRegex(OSError, "injected concurrent edit"):
            self.install(app=app)
        self.assertEqual((self.agent / "models.json").read_bytes(), replacement)
        self.assertFalse((self.home / ".local/bin/colab-llm").exists())

    def test_bad_json_and_unmanaged_conflicts_fail_before_writes(self) -> None:
        for value in (b"malformed fixture (not a credential)", b"[]", b'{"providers":[]}', b'{"providers":{"colab":{"models":[{}]}}}'):
            target = self.seed("models.json", value)
            before = self.snapshot()
            with self.assertRaises(BootstrapError): self.install()
            self.assertEqual(self.snapshot(), before)
            target.unlink()
        self.install()
        (self.home / ".local/share/colab-llm/colab-llm").write_text("local edit")
        before = self.snapshot()
        with self.assertRaisesRegex(BootstrapError, "reconcile manually"): self.install()
        self.assertEqual(self.snapshot(), before)

    def test_a_receipt_under_its_former_name_vouches_for_nothing(self) -> None:
        """A home a sync before the project's rename left (the receipt named .dotfiles-managed.json, which earlier
        syncs renamed) is no longer read: its files are not ours to overwrite, so the install refuses and changes
        nothing (fail safe). Mutation caught: read_receipt falling back to the former name again."""
        self.install()
        code = self.home / ".local/share/colab-llm"
        launcher = self.home / ".local/bin/colab-llm"
        launcher.write_bytes(launcher.read_bytes() + b"# drift\n")
        receipt = json.loads((code / ".loomatic-managed.json").read_text())
        receipt["files"]["launcher"] = hashlib.sha256(launcher.read_bytes()).hexdigest()
        (code / ".loomatic-managed.json").unlink()
        (code / ".dotfiles-managed.json").write_text(json.dumps(receipt, indent=2, sort_keys=True) + "\n")
        before = self.snapshot()
        with self.assertRaisesRegex(BootstrapError, "reconcile manually"):
            self.install()
        self.assertEqual(self.snapshot(), before)

    def test_symlink_and_repo_target_refused(self) -> None:
        outside = self.root / "outside"
        outside.mkdir()
        (self.home / ".local").symlink_to(outside, target_is_directory=True)
        with self.assertRaisesRegex(BootstrapError, "symlinked"): self.install()
        self.assertEqual(list(outside.iterdir()), [])
        (self.home / ".local").unlink()
        with patch.dict(os.environ, {"PI_CODING_AGENT_DIR": str(REPO / "pi/.pi/agent")}):
            with self.assertRaisesRegex(BootstrapError, "repository"): self.install()
        with patch.dict(os.environ, {"PI_CODING_AGENT_DIR": "relative/agent"}):
            with self.assertRaisesRegex(BootstrapError, "absolute"): self.install()

    def test_update_source_and_local_config_seeds(self) -> None:
        self.install()
        config = self.home / ".config/colab-llm"
        doc = json.loads((config / "profiles.json").read_text())
        doc["profiles"][doc["default"]]["max_len"] = 12345
        (config / "profiles.json").write_text(json.dumps(doc))
        prompt = config / "system-append.md"
        prompt.rename(prompt.with_suffix(".md.off"))
        repo = self.root / "updated-repo"
        shutil.copytree(REPO / "tools/gpu/providers/colab", repo / "tools/gpu/providers/colab")
        shutil.copytree(REPO / "tools/gpu/catalog", repo / "tools/gpu/catalog")
        for package in ("pi-colab", "pi-gpu-common"):
            shutil.copytree(REPO / "pi/.pi/agent/packages" / package, repo / "pi/.pi/agent/packages" / package)
        launcher = repo / "tools/gpu/providers/colab/colab-llm"
        launcher.write_text(launcher.read_text() + "\n# new managed revision\n")
        self.install(app=self.app(repo=repo))
        self.assertEqual((self.home / ".local/share/colab-llm/colab-llm").read_bytes(), launcher.read_bytes())
        self.assertEqual(json.loads((config / "profiles.json").read_text()), doc)
        self.assertFalse(prompt.exists())

    def test_local_cli_proxy_and_stop_without_cache_or_auth(self) -> None:
        self.install()
        for command in ("--help", "profiles", "pi-sync"):
            self.assertEqual(self.run_cli(command).returncode, 0)
        self.assertFalse((self.home / ".local/state/colab-llm").exists())
        calls = self.root / "calls"
        fake_colab = self.fake("colab", f'printf "%s\\n" "$*" >> {str(calls)!r}; exit 0')
        self.fake("ssh", f'printf "ssh %s\\n" "$*" >> {str(calls)!r}; exit 7')
        with patch.dict(os.environ, {"COLAB_BIN": str(fake_colab)}):
            self.assertNotEqual(self.run_cli("up", "test-t4").returncode, 0)  # no key, no allocation
            self.assertFalse(calls.exists())
            result = self.run_cli("stop")
            self.assertEqual(result.returncode, 0, result.stderr)
            commands = calls.read_text().splitlines()
            self.assertEqual(commands[0], "stop -s llm")
            self.assertFalse(any("cache" in line or "usage" in line or "new" in line for line in commands))
            self.assertNotIn("failed:", result.stdout)
            proxy = self.home / ".local/share/colab-llm/lib/proxy.sh"
            result = subprocess.run([str(proxy), "llm"], capture_output=True, text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(calls.read_text().splitlines(), commands)
            store = self.home / ".config/colab-cli/sessions.json"
            store.parent.mkdir(parents=True)
            store.write_text('{"llm": {"fixture": true}}')
            result = subprocess.run([str(proxy), "llm"], capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("ssh --proxy-mode -s llm -i", calls.read_text())
            # A broken personal profile must never block the shared stop path.
            (self.home / ".config/colab-llm/profiles.json").write_text("invalid fixture JSON")
            self.assertEqual(self.run_cli("stop").returncode, 0)
            # Failure to stop is not presented as a successful shutdown.
            fake_colab.write_text("#!/usr/bin/env bash\nexit 7\n")
            self.assertNotEqual(self.run_cli("stop").returncode, 0)

    def test_proxy_survives_parent_job_hangup(self) -> None:
        self.install()
        store = self.home / ".config/colab-cli/sessions.json"
        store.parent.mkdir(parents=True)
        store.write_text('{"llm": {"fixture": true}}')
        # Simulate the HUP delivered when the launching job's terminal (its mux-job window) closes.
        # No SSH/auth: the fake CLI merely signals itself and reports survival.
        fake_colab = self.fake("colab", "kill -HUP $$\nprintf 'bridge-alive\\n'")
        proxy = self.home / ".local/share/colab-llm/lib/proxy.sh"
        with patch.dict(os.environ, {"COLAB_BIN": str(fake_colab)}):
            result = subprocess.run([str(proxy), "llm"], capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), "bridge-alive")

    def test_stubbed_up_with_native_bash_and_empty_include_list(self) -> None:
        self.install()
        # All external operations and credential readers are fake, including
        # the macOS Keychain command; even the public HF metadata request is disabled.
        fake_colab = self.fake("colab", 'if [ "$1" = sessions ]; then echo "[llm] endpoint | Hardware: T4 | Shape: STANDARD"; fi')
        credential_reader = self.root / "credential-reader-called"
        self.fake("security", f'touch {str(credential_reader)!r}; exit 1')
        self.fake("scp", "exit 0")
        self.fake("ssh", '''case "$*" in
          *"probe.sh setup"*) printf 'install=done\\ndl=done\\nbytes=0\\n' ;;
          *"probe.sh boot"*) printf 'health=200\\nalive=1\\ntotal=0\\n' ;;
        esac
        exit 0''')
        installed = self.home / ".local/share/colab-llm"
        (installed / "lib/hfsize.py").write_text("print(0)\n")
        key = self.home / ".local/state/colab-llm/ssh/id_ed25519"
        key.parent.mkdir(parents=True)
        key.write_text("not-a-key-test-fixture")
        with patch.dict(os.environ, {"COLAB_BIN": str(fake_colab), "HF_TOKEN": "", "COLAB_LLM_USE_HF_TOKEN": "0"}):
            result = subprocess.run(["/bin/bash", str(installed / "colab-llm"), "up", "test-t4"],
                                    text=True, capture_output=True, timeout=15)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("ready: colab/test-t4", result.stdout)
        self.assertFalse(credential_reader.exists(), "Public model must not query Keychain")
        self.assertEqual(key.read_text(), "not-a-key-test-fixture")

    def test_cancelled_inflight_allocation_is_stopped(self) -> None:
        self.install()
        calls = self.root / "allocation-calls"
        cancel = self.root / "cancel"
        fake_colab = self.fake("colab", f'''printf '%s\\n' "$*" >> {str(calls)!r}
        if [ "$1" = new ]; then touch {str(cancel)!r}; fi
        exit 0''')
        self.fake("ssh", "exit 7")
        key = self.home / ".local/state/colab-llm/ssh/id_ed25519"
        key.parent.mkdir(parents=True)
        key.write_text("not-a-key-fixture")
        with patch.dict(os.environ, {"COLAB_BIN": str(fake_colab), "COLAB_LLM_CANCEL_FILE": str(cancel)}):
            result = self.run_cli("start", "T4")
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("allocation cancelled", result.stdout)
            self.assertEqual(calls.read_text().splitlines(), ["sessions", "new -s llm --gpu T4", "stop -s llm"])
            calls.unlink()
            self.assertNotEqual(self.run_cli("start", "T4").returncode, 0)
            self.assertFalse(calls.exists(), "already-cancelled job must not query or allocate")

    def test_idle_watch_stops_the_vm_when_vllm_is_quiet(self) -> None:
        import threading
        from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
        self.install()
        calls = self.root / "idle-calls"
        fake_colab = self.fake("colab", f"printf '%s\\n' \"$*\" >> {str(calls)!r}; exit 0")
        self.fake("ssh", "exit 0")
        metrics = {"text": 'vllm:num_requests_running{model_name="m"} 1\nvllm:prompt_tokens_total{model_name="m"} 10\n'}

        class Metrics(BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                data = metrics["text"].encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *args: object) -> None:
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Metrics)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        state = self.home / ".local/state/colab-llm/serving-llm"
        state.parent.mkdir(parents=True, exist_ok=True)
        state.write_text("profile=test-t4\n")
        env = {"COLAB_BIN": str(fake_colab), "COLAB_LLM_PORT": str(server.server_address[1]), "COLAB_LLM_IDLE_POLL": "1"}
        with patch.dict(os.environ, env):
            watch = subprocess.Popen([str(self.home / ".local/bin/colab-llm"), "idle-watch", "0.05"], text=True,
                                     stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=os.environ.copy())
            time.sleep(4.5)  # a running request: never idle
            self.assertIsNone(watch.poll())
            self.assertFalse(calls.exists())
            metrics["text"] = 'vllm:num_requests_running{model_name="m"} 0\nvllm:prompt_tokens_total{model_name="m"} 10\n'
            output, _ = watch.communicate(timeout=20)
        self.assertIn("idle for", output)
        self.assertEqual(calls.read_text().splitlines(), ["stop -s llm"])
        self.assertFalse(state.exists())
        self.assertFalse((self.home / ".local/state/colab-llm/idle-llm.pid").exists())

    def test_cancel_job_stops_the_recorded_mux_job_on_its_backend(self) -> None:
        # `colab-llm stop` (and /colab stop) cancel the Pi job through its record: cancel marker, mux-job stop on the
        # recorded backend, snapshot and record gone. A fake mux-job; no Rex, Herdr or Colab call.
        self.install()
        state = self.home / ".local/state/colab-llm"
        (state / "env").mkdir(parents=True)
        record = state / "job-llm.json"
        calls = self.root / "mux-calls"
        cancel = self.home / ".local/share/colab-llm/lib/colab_profiles.py"

        def cancel_job(rc: int, said: str = "") -> subprocess.CompletedProcess[str]:
            self.fake("mux-job", f'echo "$MUX_BACKEND $*" >>{str(calls)!r}; {said} exit {rc}')
            record.write_text(json.dumps({"run": "colab-llm-llm-1-2", "job": "colab-llm", "backend": "herdr",
                                          "command": "up", "args": ["up", "test-t4"]}))
            (state / "env/colab-llm-llm-1-2").write_text("export HOME=/nowhere\n")
            return subprocess.run([sys.executable, "-I", str(cancel), "cancel-job", "llm"], text=True,
                                  capture_output=True, env=os.environ.copy(), timeout=30)

        result = cancel_job(0)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(calls.read_text().splitlines(), ["herdr stop colab-llm"])
        self.assertTrue((state / "cancel-colab-llm-llm-1-2").exists())
        self.assertFalse((state / "env/colab-llm-llm-1-2").exists())
        self.assertFalse(record.exists())
        # A job mux-job no longer knows (cleaned or pruned) is over: the record goes too.
        self.assertEqual(cancel_job(1, 'echo "colab-llm: no such job";').returncode, 0)
        self.assertFalse(record.exists())
        # A stop that fails keeps the record (the cleanup handle) and says so.
        result = cancel_job(1, 'echo "colab-llm: stopped (exit 143); window still open: w1";')
        self.assertIn("Local deletion not confirmed", result.stdout)
        self.assertTrue(record.exists())
        # A record of the former tmux runner is named, not guessed at.
        record.write_text(json.dumps({"session": "colab-llm-llm-1-2", "command": "up", "args": ["up"]}))
        result = subprocess.run([sys.executable, "-I", str(cancel), "cancel-job", "llm"], text=True,
                                capture_output=True, env=os.environ.copy(), timeout=30)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("former tmux job runner", result.stderr)
        self.assertTrue(record.exists())

    def test_custom_pi_sync_is_idempotent(self) -> None:
        custom = self.root / "agent"
        with patch.dict(os.environ, {"PI_CODING_AGENT_DIR": str(custom)}):
            self.install()
            path = custom / "models.json"
            before = path.read_bytes()
            self.assertEqual(self.run_cli("pi-sync").returncode, 0)
            self.assertEqual(path.read_bytes(), before)
            self.assertFalse(self.agent.exists())
        document = load_profiles(REPO / "tools/gpu/providers/colab/profiles.json")
        desired = provider(document, "18000")
        merged = merge_models({}, desired)
        self.assertEqual(merge_models(merged, desired), merged)
        with self.assertRaises(ValueError): provider(document, "invalid")

    def test_colab_models_join_an_existing_model_scope(self) -> None:
        self.seed("settings.json", b'{"enabledModels":["zai/glm-5.3-flash","colab/x"]}')
        self.install()
        settings = json.loads((self.agent / "settings.json").read_text())
        self.assertEqual(settings["enabledModels"], ["zai/glm-5.3-flash", "colab/x", "colab/*"])
        self.assertEqual(colab_llm.plan(REPO, self.home), [])  # added once, then stable

    def test_existing_colab_glob_is_kept_and_no_scope_is_not_created(self) -> None:
        self.seed("settings.json", b'{"enabledModels":["colab/*","zai/glm-5.3-flash"]}')
        self.install()
        self.assertEqual(json.loads((self.agent / "settings.json").read_text())["enabledModels"], ["colab/*", "zai/glm-5.3-flash"])
        self.seed("settings.json", b'{"theme":"local"}')
        self.install()
        settings = json.loads((self.agent / "settings.json").read_text())
        self.assertNotIn("enabledModels", settings)  # Pi offers every model without a scope
        self.assertEqual(settings["theme"], "local")

    def test_tunnel_ssh_master_does_not_inherit_launcher_stdio(self) -> None:
        """fable-b #3: the persistent ssh -f master must not inherit the launcher's stdout/stderr."""
        self.install()
        key = self.home / ".local/state/colab-llm/ssh/id_ed25519"
        key.parent.mkdir(parents=True)
        key.write_text("not-a-key-test-fixture")
        self.fake("ssh", '''case "$*" in
          *"-f"*"-L"*) echo "channel 3: open failed: connect failed" >&2 ;;
        esac
        exit 0''')
        result = self.run_cli("tunnel")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("channel 3: open failed: connect failed", result.stdout + result.stderr)

    def test_logs_rejects_non_numeric_line_count_without_calling_ssh(self) -> None:
        """carbon-b F14: colab-llm logs must validate its line count instead of interpolating shell metacharacters."""
        self.install()
        ssh_log = self.root / "ssh.log"
        self.fake("ssh", f'printf "%s\\n" "$*" >> {str(ssh_log)!r}; exit 0')
        for bad in ("40; touch /tmp/pwn", "$(id)", "abc", "-5", "10 20"):
            with self.subTest(bad=bad):
                res = self.run_cli("logs", bad)
                self.assertNotEqual(res.returncode, 0, f"accepted invalid line count {bad!r}")
                self.assertFalse(ssh_log.exists(), f"ssh called for invalid line count {bad!r}")
        ok = self.run_cli("logs", "25")
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assertIn("tail -n 25", ssh_log.read_text())

    def test_pull_rejects_invalid_repo_arguments_without_calling_ssh(self) -> None:
        """carbon-b F14: colab-llm pull must validate/quote non-profile repo arguments before remote setup.sh."""
        self.install()
        key = self.home / ".local/state/colab-llm/ssh/id_ed25519"
        key.parent.mkdir(parents=True)
        key.write_text("not-a-key-test-fixture")
        ssh_log = self.root / "ssh.log"
        self.fake("scp", "exit 0")
        self.fake("ssh", f'printf "%s\\n" "$*" >> {str(ssh_log)!r}; exit 0')
        for bad in ("org/model; touch /tmp/pwn", "org/model$(id)", "org/model`id`", "org/model with spaces", "--flag"):
            with self.subTest(bad=bad):
                res = self.run_cli("pull", bad)
                self.assertNotEqual(res.returncode, 0, f"accepted invalid repo {bad!r}")
                self.assertFalse(ssh_log.exists(), f"ssh called for invalid repo {bad!r}")
        ok = self.run_cli("pull", "org/model")
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assertIn("org/model", ssh_log.read_text())

    def test_serve_and_setup_do_not_inject_unquoted_env_into_remote_shell(self) -> None:
        """carbon-b F14: GPU_UTIL (serve.sh) and VLLM_VERSION (setup.sh) must not execute shell metacharacters."""
        self.install()
        installed = self.home / ".local/share/colab-llm"
        (installed / "lib/hfsize.py").write_text("print(0)\n")
        key = self.home / ".local/state/colab-llm/ssh/id_ed25519"
        key.parent.mkdir(parents=True)
        key.write_text("not-a-key-test-fixture")
        fake_colab = self.fake("colab", 'if [ "$1" = sessions ]; then echo "[llm] endpoint | Hardware: T4 | Shape: STANDARD"; fi')
        self.fake("scp", "exit 0")
        for var, prefix, needle, stub in (
            ("GPU_UTIL", "0.90", "/content/serve.sh", "bash /content/serve.sh"),
            ("VLLM_VERSION", "0.32.0", "/content/setup.sh", "bash /content/setup.sh"),
        ):
            with self.subTest(var=var):
                probe_dir = self.root / f"probe-{var}"
                probe_dir.mkdir()
                marker = probe_dir / "injected"
                value = f"{prefix}; touch {shlex.quote(str(marker))} #"
                ssh_cmds = self.root / f"ssh-cmds-{var}.log"
                self.fake("ssh", f'''cmd="${{@: -1}}"
                printf '%s\\n' "$cmd" >> {str(ssh_cmds)!r}
                case "$*" in
                  *"probe.sh setup"*) printf 'install=done\\ndl=done\\nbytes=0\\n' ;;
                  *"probe.sh boot"*) printf 'health=200\\nalive=1\\ntotal=0\\n' ;;
                esac
                exit 0''')
                env = {"COLAB_BIN": str(fake_colab), "HF_TOKEN": "", "COLAB_LLM_USE_HF_TOKEN": "0",
                       "COLAB_LLM_IDLE_MIN": "0", var: value}
                with patch.dict(os.environ, env):
                    res = self.run_cli("up", "test-t4")
                if res.returncode == 0:
                    matched = [line for line in ssh_cmds.read_text().splitlines() if needle in line]
                    self.assertTrue(matched, f"no ssh command containing {needle}")
                    for remote in matched:
                        subprocess.run(["/bin/bash", "-c", remote.replace(stub, "true")],
                                       cwd=probe_dir, capture_output=True, text=True, timeout=10)
                    self.assertFalse(marker.exists(),
                                     f"{var} injected command into remote shell: {matched!r}")


if __name__ == "__main__":
    unittest.main()
