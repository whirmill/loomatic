# Shared skill and Pi resource provenance

Since 2026-10-24 the method skills live in the shared, harness-neutral `skills/`
tree, installed into Pi, Claude Code and Codex. They were first adapted
for Pi from this repository's Codex component; the Codex originals listed below were
then retired in favor of these shared versions (Claude's native variants of
implementation, exploration and incident-triage were merged in, and three Python
references were brought over from Codex). There is no runtime reference or
automatic synchronization. The origin paths below are former paths of this repository, from before
its public snapshot.

| Resource | Origin (former path) | Upstream / license | Adaptation |
|---|---|---|---|
| skills/git-publish-workflow | codex/.codex/skills/git-publish-workflow | first-party | Merged with the former Pi wrapper; Codex agents/forks removed |
| skills/forge-pr-workflow | codex/.codex/skills/github-pr-workflow | first-party | Pi GitHub policy: mandatory issue, draft PR, ready only on request, linked Project only; renamed from github-pr-workflow when extended to GitLab MRs |
| skills/exploration (documentation research) | codex/.codex/skills/docs-research-workflow | first-party | Folded into exploration; harness-native web tools |
| skills/security-audit (method) | codex/.codex/skills/security-review-workflow | first-party | Compact threat-model method; read-only inspection allowed |
| skills/browser-debug | codex/.codex/skills/browser-debug | first-party | playwright-cli only; helper and config copied unchanged |
| skills/discord | new (first-party) | first-party | Drives the loomcord CLI (tools/discord/cmd/loomcord; formerly discord-bot); no Codex origin |
| skills/semgrep | skills/implementation and skills/security-audit (Semgrep paragraphs) | first-party | Optional skill of the semgrep component; local rules only |
| skills/api-probes | skills/implementation (API probes section) | first-party | Optional skill of the posting component; text moved unchanged |
| skills/database-workflow | codex/.codex/skills/database-workflow | first-party | Routing removed; psql and Redis/Valkey guidance added |
| skills/incident-triage | codex/.codex/skills/incident-triage-workflow | first-party | Shell-first; Pi-local runbook registry; no Codex paths |
| skills/modern-python | codex/.codex/skills/modern-python | trailofbits/skills (plugins/modern-python); upstream license applies | uv, pyproject, pep723, migration, Ruff and testing references kept; pep723-scripts wording fixed |
| skills/frontend-design | codex/.codex/skills/frontend-skill | openai/skills (.curated/frontend-skill), Apache-2.0 (LICENSE.txt) | Accessibility core merged; agents/openai.yaml dropped |
| skills/frontend-design/references/WCAG.md | codex/.codex/skills/accessibility | addyosmani/web-quality-skills; upstream license applies | Copied unchanged; A11Y-PATTERNS.md not copied |
| project-resources/azure-devops-pipeline-triage | codex/.codex/skills/azure-devops-pipeline-triage | first-party | Project-scoped; delegation section replaced |
| dotfiles/pi/.pi/agent/prompts/handoff.md | codex/.codex/skills/orchestration-workflow/assets/handoff.md | first-party | Reduced to a prompt template |

Not adapted: onepassword-environments (intentionally MCP-only), orchestration
helpers and contract v2 (unused), Codex agent profiles, bundles and openai.yaml.
