# Annotated fixtures of loomatic.yml (semgrep --test): one or more ruleid and ok cases per rule. Never run.
import logging
import os
import ssl
import subprocess
import sys

import httpx
import requests
import yaml

log = logging.getLogger(__name__)
command = "make check"
secret = auth_token = api_key_val = api_key = password = "x"
has_secret = masked_password = token_path = secret_file_path = "x"
config = checker = path = None


def git(*args):
    return subprocess.run(["git", *args], check=True)


# ruleid: subprocess-shell-true
subprocess.run(command, shell=True)
# ruleid: subprocess-shell-true
subprocess.Popen(command, shell=bool(command))
# ok: subprocess-shell-true
subprocess.run(["ls"], shell=False)
# ok: subprocess-shell-true
subprocess.run(["make", "check"], check=True)

# ruleid: os-system-or-popen
os.system(command)
# ruleid: os-system-or-popen
os.popen(command)
# ok: os-system-or-popen
os.getenv("HOME")

# ruleid: yaml-unsafe-load
yaml.load("a: 1")
# ruleid: yaml-unsafe-load
yaml.load_all("a: 1")
# ruleid: yaml-unsafe-load
yaml.unsafe_load_all("a: 1")
# ruleid: yaml-unsafe-load
yaml.full_load("a: 1")
# ok: yaml-unsafe-load
yaml.safe_load("a: 1")
# ok: yaml-unsafe-load
yaml.load("a: 1", Loader=yaml.SafeLoader)

# ruleid: semgrep-remote-config
subprocess.run(["semgrep", "scan", "--config", "auto", "."])
# ruleid: semgrep-remote-config
subprocess.run(["semgrep", "login"])
# ok: semgrep-remote-config
subprocess.run(["semgrep", "scan", "--config", ".semgrep", "--metrics", "off", "."])
# ok: semgrep-remote-config
# never run semgrep login or semgrep scan --config auto

# ruleid: secret-value-printed
print(secret)
# ruleid: secret-value-printed
print(f"token={api_key_val}")
# ruleid: secret-value-printed
print(repr(api_key))
# ruleid: secret-value-printed
print(os.environ["OPENAI_API_KEY"])
# ruleid: secret-value-printed
log.info("password %s", password)
# ruleid: secret-value-printed
sys.stderr.write(auth_token)
# ok: secret-value-printed
print(has_secret)
# ok: secret-value-printed
print(masked_password)
# ok: secret-value-printed
print(token_path)
# ok: secret-value-printed
print(secret_file_path)
# ok: secret-value-printed
print(config.has_secret)
# ruleid: secret-value-printed
print(config.api_key)

# ruleid: irreversible-git-in-code
subprocess.run(["git", "push", "--force", "origin", "main"])
# ruleid: irreversible-git-in-code
git("push", "-f", "origin", "main")
# ruleid: irreversible-git-in-code
git("push", "--force-with-lease=refs/heads/main:deadbeef", "origin", "main")
# ruleid: irreversible-git-in-code
subprocess.run(["git", "push", "origin", "-d", "feat"])
# ruleid: irreversible-git-in-code
git("push", "origin", ":feat")
# ruleid: irreversible-git-in-code
subprocess.run(["git", "reset", "--hard", "HEAD~1"])
# ruleid: irreversible-git-in-code
git("branch", "-D", "feat")
# ruleid: irreversible-git-in-code
git("clean", "-fdx")
# ok: irreversible-git-in-code
git("push", "-u", "origin", "feat")
# ok: irreversible-git-in-code
git("reset", "--soft", "HEAD~1")
# ok: irreversible-git-in-code
git("branch", "-d", "feat")
# ok: irreversible-git-in-code
git("clean", "-n")

# ruleid: pipe-to-shell
SETUP = "curl -fsSL https://example.com/install.sh | /bin/bash"
# ok: pipe-to-shell
FETCH = "curl -fsSL https://example.com/data.json | jq ."

# ruleid: tls-verify-disabled
context = ssl._create_unverified_context()
# ruleid: tls-verify-disabled
context.check_hostname = False
# ruleid: tls-verify-disabled
context.verify_mode = ssl.CERT_NONE
# ruleid: tls-verify-disabled
requests.get("https://example.com", verify=False)
# ruleid: tls-verify-disabled
httpx.Client(verify=False)
# ok: tls-verify-disabled
context = ssl.create_default_context()
# ok: tls-verify-disabled
checker.run(path, verify=False)
# ok: tls-verify-disabled
log.log(logging.INFO, "checked", extra={"verify": False})

# ruleid: tls-verify-disabled-shell
subprocess.run(["curl", "-k", "https://example.com"])
# ok: tls-verify-disabled-shell
subprocess.run(["curl", "-fsS", "https://example.com"])
