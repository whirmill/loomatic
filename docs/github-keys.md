# GitHub keys: commit signing and SSH authentication

Two independent concerns, each with its own keys:

| Purpose | Who | Key | GitHub key type |
|---|---|---|---|
| Commit/tag signing | your own shells | your own key: a key file or one your SSH agent holds (1Password optional) | Signing |
| Commit/tag signing | Codex | `~/.ssh/id_ed25519_codex_github` | Signing |
| Commit/tag signing | Claude Code | `~/.ssh/id_ed25519_claude_github` | Signing |
| Commit/tag signing | Pi | `~/.ssh/id_ed25519_pi_github` | Signing |
| Commit/tag signing | Antigravity CLI (`agy`) | `~/.ssh/id_ed25519_antigravity_github` | Signing |
| SSH authentication to `github.com` | everyone | `~/.ssh/id_ed25519_herdr_auth` ("herdr auth") | Authentication |
| SSH to the other saved Rex hosts and Herdr machines | everyone on this machine | the same `~/.ssh/id_ed25519_herdr_auth` | (none: the target's `authorized_keys`) |

Every commit carries your identity (`user.name`/`user.email` from
`~/.gitconfig.local`); only the signing key differs. Harness keys and the auth
key have no passphrase so unattended sessions never wait for an agent prompt. All
private keys, `~/.gitconfig.local`, `~/.ssh/config.local` and
`~/.config/git/allowed_signers` are machine-local and never committed.

## Signing

The `git` component installs `~/.local/bin/agent-aware-ssh-sign`
(source `git/bin/agent-aware-ssh-sign`), selected as `gpg.ssh.program` in
`~/.gitconfig.local` (see `git/.gitconfig.local.example`).

- **Which key.** The signer walks parent processes to the nearest harness:
  `claude` (or `…/@anthropic-ai/claude-code/…`), `codex`/`codex-*`, `pi` (or
  `…/pi-coding-agent/…`), `agy`/`antigravity`. It stops at `herdr`, `tmux`, `screen`, `zellij`, `sshd`
  and `login`, so panes of a multiplexer started inside a harness still use
  your own signer. Environment markers (`CODEX_THREAD_ID`, `CLAUDECODE`,
  `PI_CODING_AGENT`, `ANTIGRAVITY_AGENT`) are ignored because they are inherited and leak.
- **Identity guard.** A harness key signs only when the committer or tagger equals
  the configured `user.name <user.email>`, evaluated without `git -c` and
  `GIT_CONFIG_*` overrides. The author may differ (for example a rebased
  contribution).
- **Fail closed.** A missing harness key fails the commit; it never falls back to
  another key.
- **Your own shells.** With nothing configured they sign with plain `ssh-keygen`:
  `user.signingkey` names a private key file, or a public key your `ssh-agent`
  holds. To sign through 1Password, opt in in `~/.gitconfig.local`:

  ```ini
  [agent-aware-ssh-sign]
    userProgram = 1password
  ```

  The signer then runs 1Password's `op-ssh-sign` (on PATH, else
  `/Applications/1Password.app/Contents/MacOS/op-ssh-sign` or
  `/opt/1Password/op-ssh-sign`) and fails if none is installed. Any other value is
  the program to run; `OP_SSH_SIGN_PROGRAM` in the environment overrides both. The
  setting is read only from your global configuration (`~/.gitconfig` and its
  includes): a repository's `.git/config`, `git -c` and `GIT_CONFIG_*` cannot
  choose the program that signs as you.
- Verification (`-Y verify`, `find-principals`, …) always goes to `ssh-keygen`.

Commands typed with `!` inside a harness run as that harness's children and sign
with its key: test your own path from a separate terminal.

## Authentication

`~/.ssh/config.local` routes all SSH to `github.com` through one unattended key,
before any agent rule for `Host *` (such as the opt-in 1Password one):

```sshconfig
Host github.com
  HostName github.com
  User git
  IdentityFile ~/.ssh/id_ed25519_herdr_auth
  IdentitiesOnly yes
  IdentityAgent none
  AddKeysToAgent no
  UseKeychain no
```

SSH cannot choose a key per calling process, so authentication stays one
harness-agnostic key. `gh` and HTTPS remotes use the `gh` credential helper
instead and are unaffected.

## Setup on a new machine

```sh
for h in codex claude pi antigravity; do
  ssh-keygen -t ed25519 -N '' -C "${h}-github-signing-$(date +%F)" -f ~/.ssh/id_ed25519_${h}_github
done
ssh-keygen -t ed25519 -N '' -C "herdr-github-auth-$(date +%F)" -f ~/.ssh/id_ed25519_herdr_auth
python3 scripts/bootstrap.py install --yes --packages git,ssh --skip-dependency-install
```

1. In `~/.gitconfig.local` set `user.name`, `user.email`, your signing key as
   `user.signingkey` (a private key file, or the public key your agent or
   1Password holds, with `agent-aware-ssh-sign.userProgram = 1password` for the
   latter), `commit.gpgsign = true`, `gpg.format = ssh`,
   `gpg.ssh.program = ~/.local/bin/agent-aware-ssh-sign` and
   `gpg.ssh.allowedSignersFile = ~/.config/git/allowed_signers`.
2. Write `~/.config/git/allowed_signers`, one line per signing key:

   ```sh
   email=$(git config --global --includes user.email)
   { echo "$email $(git config --global --includes user.signingkey)"
     for h in codex claude pi antigravity; do awk -v e="$email" '{print e" "$1" "$2}' ~/.ssh/id_ed25519_${h}_github.pub; done
   } > ~/.config/git/allowed_signers
   ```

   `git config --global` does not follow `[include]` without `--includes`.
3. Add the `Host github.com` block above to `~/.ssh/config.local`.
4. On GitHub (Settings → SSH and GPG keys → New SSH key) add the harness
   public keys with **Key type: Signing Key**, and `id_ed25519_herdr_auth.pub` with
   **Key type: Authentication Key**. The same public key can be registered as both
   types; one type does not imply the other.

## More than one machine

Each machine has its own harness signing keys and its own authentication key,
generated there, so a private key never travels and a lost laptop is revoked
alone. Name them after the host in the comment and the GitHub title, for
example `ssh-keygen -t ed25519 -N '' -C "claude-github-signing-$(hostname -s)-$(date +%F)" -f ~/.ssh/id_ed25519_claude_github`,
and register them as above. The identity (`user.name`, `user.email`) and your
own signing key can be the same everywhere (for example one 1Password holds). `~/.config/git/allowed_signers`
on every machine lists the signing keys of all machines, so `git log
--show-signature` trusts commits made on the others; add each new machine's
keys on the existing ones. `gh auth login` is per machine (protocol SSH, no key
upload: the authentication key is registered by hand).

If you use more than one machine with remote lanes, the machines reach each other
with the herdr auth key, never through an interactive agent: Rex's and Herdr's
links to a saved machine, `lane` remote lanes, `forge-task finish`'s
fast-forward and post-merge steps, the machine report and `mux-service`
forwards all connect unattended, and an
agent prompt would stall them (a respawned forward would wait for approval
while nobody looks). For each saved machine (each Rex host in `rex hosts`
and each Herdr machine in `herdr machine list`), on the
machine that connects: add its public `id_ed25519_herdr_auth.pub` to the
target's `~/.ssh/authorized_keys`, and a block in `~/.ssh/config.local` before
any agent rule for `Host *`:

```sshconfig
Host <address> <label>
  HostName <address>
  User <user>
  IdentityFile ~/.ssh/id_ed25519_herdr_auth
  IdentitiesOnly yes
  IdentityAgent none
```

The other direction uses that machine's own herdr auth key the same way, only
when it is needed (a machine that accepts no SSH needs nothing).
`scripts/check_machines.py` warns about any saved machine whose SSH still goes
through an agent. The trade-off is explicit: any process of this user on the
connecting machine can open a shell on the target without a prompt.

## Verification

```sh
ssh -T git@github.com                                  # Hi <user>! You've successfully authenticated…
git log -1 --format='%G? %GF %cn <%ce>'                # G, expected fingerprint, your identity
gh api repos/<owner>/<repo>/commits/<sha> --jq '.commit.verification | "\(.verified) \(.reason)"'
uv run pytest scripts/test_agent_signing.py           # hermetic process-tree tests
```

Expected fingerprints: `ssh-keygen -lf ~/.ssh/id_ed25519_<harness>_github.pub`.

## Rotation and renaming

GitHub keys cannot be renamed: delete the entry and add the same public key again
with the new title. Commits signed by a removed signing key show as unverified
until the key is registered again. To rotate, generate the new key, register it,
update `allowed_signers`, then delete the old entry.

## Troubleshooting

| Symptom | Cause |
|---|---|
| GitHub `unknown_key` on a harness commit | key registered as Authentication, not Signing |
| `refusing to sign as '…'` | committer/tagger is not the configured identity (`git -c user.email=…`, `GIT_COMMITTER_*`) |
| `signing key not found` | the harness key file is missing |
| `Permission denied (publickey)` | the auth key is not registered as an Authentication key, or `config.local` points at another key |
| `WARNING: UNPROTECTED PRIVATE KEY FILE` for a `.pub` file | harmless: a block also lists an agent's public-key selector (`IdentityFile …pub`), which SSH cannot use with `IdentityAgent none`; scope that selector to its own host |
| `userProgram = 1password, but op-ssh-sign is not installed` | the 1Password opt-in is set on a machine without 1Password |
| `gpg.ssh.allowedSignersFile needs to be configured` | `allowed_signers` not configured or missing |

## Limits

The signer is a guard, not a sandbox: a process that can read a harness private
key can sign with it directly, and a repository-local `user.email` counts as the
configured identity.

## 1Password (opt-in)

No shipped default uses 1Password. To use its SSH agent and
signer, add both halves to your machine-local files (or to your private overlay,
whose `~/.ssh/config.local` and `~/.gitconfig.local` targets write them):

- `~/.ssh/config.local`: after any `IdentityAgent none` host above, a final
  `Host *` block with 1Password's `IdentityAgent` socket (the commented recipe in
  `ssh/.ssh/config.local.example`), optionally `Include ~/.ssh/1Password/config`
  for 1Password's SSH bookmarks, and an `IdentityFile <key>.pub` for any host
  that must use one particular 1Password key (with `IdentitiesOnly yes`, SSH
  offers only listed keys).
- `~/.gitconfig.local`: `agent-aware-ssh-sign.userProgram = 1password`, with the
  1Password public key as `user.signingkey`.

### Order of `~/.ssh/config.local`

OpenSSH keeps the first value it obtains for each option, across every block
that matches, so a `Host *` agent rule shadows every host block below it. With
an agent in `~/.ssh/config.local`, keep this order:

1. Unattended hosts: `Host github.com` and each saved machine (`Host <address>
   <label>`), with the herdr auth key and `IdentityAgent none` (blocks above).
   Lanes, `forge-task finish`, the machine report and `mux-service` forwards
   use them with nobody watching.
2. Aliases that use the agent on purpose, such as a work GitHub account
   (`Host <alias>` with `HostName github.com`, `User git` and that key's public
   half as `IdentityFile`). OpenSSH matches `Host` against the alias you type,
   not the `HostName`, so `Host github.com` does not catch the alias.
3. Last, `Host *` with the agent (the optional `Include ~/.ssh/1Password/config`
   behind its own `Host *` line, then the `IdentityAgent` socket), as in
   `ssh/.ssh/config.local.example`.

macOS-only options (`UseKeychain`, the macOS 1Password socket path) belong in a
Mac's own file: in a private overlay, its `[machines.<label>.files]` table, never
the common `[files]`. Check the order with `ssh -G github.com | grep -i
identityagent` (`none` expected) and `python3 scripts/check_machines.py`, which
warns about each host this file marks `IdentityAgent none` that still resolves
through an agent, and about each saved machine that does.

Earlier versions seeded `~/.ssh/config.macos` with a 1Password `Host *` rule on
macOS (an empty file on Linux) and included it. The `ssh` component now retires
that file while it is an exact copy (`config/retired-paths.json`, into the
bootstrap backup); an edited one stays and is reported, but `~/.ssh/config` no
longer includes it: move what it holds into `~/.ssh/config.local` (check with
`ssh -G <host>`).
