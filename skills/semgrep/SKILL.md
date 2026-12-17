---
name: semgrep
description: Run Semgrep with the project's own local rules for scoped static-analysis evidence in implementation or security review. Use when a project ships Semgrep rules.
---

# Semgrep

Scan only with rules the project keeps in its repository, over an explicit scope
(the changed files or the paths under review):

```sh
semgrep scan --config <local-rules> --json --metrics off --disable-version-check <paths>
```

Never `--config auto`, registry or remote rule packs, `semgrep login`, uploads or
autonomous rule installation. Without local rules, do not scan.

Without a login, `--json` reports `extra.lines` as "requires login": read the
code at `path` and `start.line`. Treat each result as a candidate: validate it
against the source before reporting it, and report rule files, scope and exit
status with the findings. In a delegated read-only review, ask the parent before
scanning.
