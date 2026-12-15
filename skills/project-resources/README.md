# Pi project resources

Service-specific Pi skills used by only some projects. They are not synced into
~/.pi/agent; install them per project.

| Resource | Use |
|---|---|
| azure-devops-pipeline-triage | Azure DevOps pipeline and restore-job failures |
| sentry-triage | Template: fill org/project/host before installing |

## Railway (use-railway)

The Railway CLI installs and auto-syncs `use-railway` into ~/.agents/skills
(`railway skills`, manifest ~/.railway/skills.json). Managed Pi settings exclude
it globally (Codex's rendered config disables it too); Antigravity (agy) has no
setting that filters a global skill, so it loads it in every session while it is
there ([Antigravity](../../docs/antigravity.md#managed-surface)). Enable it in Pi
only in projects deployed on Railway, from the repository root:

```sh
if git ls-files --error-unmatch .pi/settings.json >/dev/null 2>&1; then
  echo ".pi/settings.json is tracked: a local exclude cannot keep changes local"
elif [ -e .pi/settings.json ]; then
  echo "add ~/.agents/skills/use-railway to the existing skills array"
else
  mkdir -p .pi
  printf '{\n  "skills": ["~/.agents/skills/use-railway"]\n}\n' > .pi/settings.json
  exclude="$(git rev-parse --git-path info/exclude)"
  grep -qxF "/.pi/settings.json" "$exclude" || echo "/.pi/settings.json" >> "$exclude"
fi
```

`/trust` the project once. The exclude file is shared by linked worktrees, but
each worktree needs its own .pi/settings.json. Do not run `railway setup agent`
or `railway skills install`: they would also write ~/.pi/agent/skills.

## Install into a project (local, not committed)

From the project repository root, with `R` pointing at this directory:

```sh
R=/path/to/loomatic/skills/project-resources
name=azure-devops-pipeline-triage
mkdir -p .pi/skills && cp -R "$R/$name" .pi/skills/
exclude="$(git rev-parse --git-path info/exclude)"
grep -qxF ".pi/skills/$name/" "$exclude" || echo ".pi/skills/$name/" >> "$exclude"
```

Then trust the project once in Pi (`/trust`): project skills load only after
project trust. `git status` should not list the copied skill. Update a copy by
repeating the `cp`; remove it with `rm -r .pi/skills/<name>` and the matching
exclude line. A delegated root in another worktree sees a project skill only if
that worktree has its own copy; otherwise put the needed evidence in its brief.
