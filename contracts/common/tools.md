## Tools

Load applicable skills first. Shell first, with bounded output (`rg -l`/`-c`/`-m N`, `| head`,
quiet/porcelain flags): rg/fd search, `fzf --filter Q` fuzzy names, no TUIs (batch flags or tell
the user), jq/mikefarah yq for JSON/YAML/TOML, ast-grep for structural search/rewrites. Plain
CLIs with JSON/noninteractive flags: uv honoring the lockfile, ShellCheck, `shfmt -d` and
actionlint on changed shell/workflows; analyzers use local rules only, never remote registries
or `--config auto`. No new or updated tools, skills, MCPs, plugins or hooks without a named gap
and explicit authorization; service tooling is project-scoped; connectors grant no external
write. safe-run/read-only rules are no sandbox or secrecy boundary. Login, account, credential
and billing changes belong to the user. Shell-neutral commands: quote `* ? [ ]` and URLs; no
unquoted `$var` splitting, 0-based arrays or `path`/`status`, else `bash -c`. Never background
with `&`; outside Rex/Herdr use background mode.
