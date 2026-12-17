---
name: api-probes
description: Save a successful API call (curl, a script) as a Posting request file in the project's collection, secrets as variables. Use when an API request is worth repeating.
---

# API probes

When a successful API call is worth repeating, save or update it as a Posting
request file in the project's collection
(`api/<area>/<operation>.posting.yaml` unless the project keeps one elsewhere):
same method, path, headers and body, with secrets and environment-specific values
as `${VARIABLE}`.

Add new variable names to `api/.env.example` with no secret values and tell the
user which to set in the ignored `api/.env`. Never write a secret value into a
collection, `.env.example`, `.env`, a commit or a PR; check
`git check-ignore -q api/.env` first and add the ignore rule when it fails.

Never run `posting` itself (a TUI): replay a saved request with curl. To seed a
collection from a spec, `posting import -t openapi|postman <spec> -o
<collection>` (experimental) also writes a `.env` in the collection's parent
directory and overwrites existing files: import into a new directory, check
`git check-ignore` and scrub secrets from the generated `.env` and
`*.posting.yaml` before committing.
