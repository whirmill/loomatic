---
name: sentry-triage
description: Inspect Sentry issues and events for this project during incident or bug triage.
---

# Sentry triage (project template)

Fill in before installing; delete lines that do not apply.

- Organization: `<org-slug>`; project(s): `<project-slug>`
- API host: `https://sentry.io` (or the region/self-hosted host: `<host>`)
- Token: `SENTRY_AUTH_TOKEN`, read-only scopes, exported from
  `~/.config/zsh/secrets.zsh`; never printed, logged or written to files.
  If `[ -n "${SENTRY_AUTH_TOKEN:-}" ]` fails in your shell, stop and report it:
  do not source the secrets file or ask for the value.

## Read-only evidence

Prefer the REST API with curl and jq (no install), or the project's own
`sentry-cli` if the repository already uses it:

```sh
auth() { printf 'header = "Authorization: Bearer %s"\n' "$SENTRY_AUTH_TOKEN"; }
auth | curl -fsS -K - \
  "<host>/api/0/projects/<org-slug>/<project-slug>/issues/?query=is:unresolved&statsPeriod=24h" \
  | jq '[.[] | {id, shortId, title, culprit, count, lastSeen, permalink}]'
auth | curl -fsS -K - \
  "<host>/api/0/issues/<issue-id>/events/latest/" | jq '{eventID, dateCreated, tags, entries: [.entries[].type]}'
```

The header goes to curl on stdin (`-K -`; `printf` is a shell builtin), so the
token is never in a process's arguments.

Check endpoint details against the current Sentry API documentation when a call
fails. Correlate the event's release, environment and stack trace with the
deployed revision and code. Event payloads can contain personal data: quote only
what the diagnosis needs.

Resolving, assigning, muting or changing alert rules are writes that need
explicit authority.
