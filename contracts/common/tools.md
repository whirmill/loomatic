## Tools

Load an applicable skill before use. Shell first, with bounded output (`rg -l`/`-c`/`-m N`,
`| head`, quiet/porcelain flags): rg/fd to search, `fzf --filter Q` for
fuzzy names, no TUIs (batch flags or tell the user), jq and mikefarah/yq
for JSON/YAML/TOML, ast-grep for structural search and rewrites. Plain CLIs
with JSON/noninteractive flags: uv honoring the lockfile, ShellCheck, `shfmt -d`
and actionlint on changed shell/workflows; static analyzers with local rules only,
never remote rule registries or `--config auto`.
No extra or updated tools, skills, MCPs, plugins or hooks without an identified
gap and explicit authorization; service
tooling stays project-scoped and connectors grant no external write. safe-run
and read-only rules are no sandbox or confidentiality boundary. Login, account,
credential and billing changes belong to the user.
Write shell-neutral commands: quote `* ? [ ]` and URLs, avoid unquoted `$var`
splitting, 0-based arrays and `path`/`status`, or use `bash -c`. Never
background with `&`: launch with loomux tools in Rex/Herdr (Processes), else
the harness's background mode.
