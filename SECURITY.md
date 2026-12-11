# Security policy

## Reporting a vulnerability

Report vulnerabilities privately through GitHub's private vulnerability
reporting: on the repository page open **Security**, then **Report a
vulnerability** (https://github.com/whirmill/loomatic/security/advisories/new).

Never report a vulnerability in a public issue, pull request or discussion, and
do not include working exploits against other people's systems.

A useful report describes the affected component (for example the bootstrap,
the lane authority guard, a hook or a harness baseline), the platform, the steps
to reproduce and the impact you expect. Remove any secret or token from logs
before you attach them.

## What to expect

This is a personal project maintained by one person, so there is no guaranteed
response time. Reports are acknowledged and assessed as soon as possible; a
confirmed issue is fixed on `main` and credited in the advisory unless you ask
otherwise. Only the latest `main` is supported.

## Scope

In scope: code and configuration in this repository, such as the bootstrap's
file handling (backups, symlinks, permissions), the lane authority guard and
the hooks it installs, secret handling in the shell and harness setup, and the
CI workflow.

Out of scope: vulnerabilities in third-party tools the bootstrap installs (Pi,
Claude Code, Codex, Antigravity, Herdr, Rex and others; report those upstream),
and the lane authority guard used as a security boundary: it is friction
against mistakes, documented as not being one.
