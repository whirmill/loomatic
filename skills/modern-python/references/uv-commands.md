# uv Command Reference

`uv` is an extremely fast Python package and project manager written in Rust. It replaces pip, virtualenv, pip-tools, pipx, and pyenv.

These commands apply to projects already using uv or an explicitly requested
migration. Use the existing interpreter/runner elsewhere; uv is not a prerequisite
for a Python edit. Prefer `uv run` within uv projects.

## Installation

Check for an existing usable runtime first. Install uv only when the requested
setup actually needs it, through the user's chosen package manager and current
permissions. Do not install globally or run an upstream installer just to follow
this reference. Missing optional tooling need not block an equivalent existing runner.

## Project Commands

### Initialize Projects

| Command | Description |
|---------|-------------|
| `uv init` | Create new project (application) |
| `uv init --package` | Create distributable package with src/ layout |
| `uv init --lib` | Create library package |
| `uv init --script file.py` | Create script with PEP 723 metadata |

### Dependency Management

| Command | Description |
|---------|-------------|
| `uv add <pkg>` | Add dependency to project |
| `uv add <pkg> --group dev` | Add to dependency group |
| `uv add <pkg> --optional feature` | Add to optional dependency |
| `uv remove <pkg>` | Remove dependency |
| `uv lock` | Update lock file without installing (only when the task changes dependencies) |

### Environment Management

uv manages its project environment automatically. Preserve existing virtual
environment workflows in projects that use another runner.

| Command | Description |
|---------|-------------|
| `uv sync --locked` | Install dependencies (creates venv if needed) |
| `uv sync --locked --all-groups` | Install all dependency groups |
| `uv sync --locked --group dev` | Install specific group |
| `uv sync --frozen` | Sync from the lock without checking its consistency with project metadata |

### Running Code

In a project with `uv.lock`, run with `--locked` so a stale lock fails instead
of being rewritten.

| Command | Description |
|---------|-------------|
| `uv run --locked <cmd>` | Run command in project venv |
| `uv run --locked python script.py` | Run Python script |
| `uv run --locked pytest` | Run pytest |
| `uv run --with pkg cmd` | Run with temporary dependency |
| `uvx ruff check .` | Run a tool once (`uv tool run`), without installing it |

### Building and Publishing

| Command | Description |
|---------|-------------|
| `uv build` | Build wheel and sdist |
| `uv build --wheel` | Build wheel only |
| `uv build --sdist` | Build sdist only |

Publishing (`uv publish`) is a release: it needs separate explicit authority.
When authorized, use trusted publishing or the `UV_PUBLISH_TOKEN` environment
variable, never a token on the command line.

## Python Versions

```bash
# Pin project to Python version (writes .python-version)
uv python pin 3.12

# Use specific version
uv run --locked --python 3.11 pytest
```

Installing interpreters (`uv python install`) or tools (`uv tool install`),
editing shell profiles and cleaning the cache change the user's machine:
only on request.

## Script Commands (PEP 723)

```bash
# Create script with inline metadata
uv init --script myscript.py

# Add dependency to script
uv add --script myscript.py requests

# Run script (auto-installs deps)
uv run myscript.py
```

## Common Workflows

### New Application Project

```bash
uv init myapp
cd myapp
uv add fastapi uvicorn
uv add --group dev ruff pytest
uv sync --locked --all-groups
uv run --locked uvicorn myapp:app
```

### New Library Package

```bash
uv init --package mylib
cd mylib
uv add --group dev ruff pytest
uv sync --locked --all-groups
uv run --locked pytest
uv build
```

### Add Tool to Existing Project

```bash
cd existing-project
uv add --group dev ruff
uv run --locked ruff check .
```

### One-off Script Execution

```bash
# Run script with dependencies (no project needed)
uv run --with requests --with rich script.py

# Or use PEP 723 inline metadata
uv run script_with_metadata.py
```

## Environment Variables

| Variable | Description |
|----------|-------------|
| `UV_CACHE_DIR` | Cache directory location |
| `UV_NO_CACHE` | Disable caching |
| `UV_PYTHON` | Default Python version |
| `UV_PROJECT` | Project directory path |
| `UV_PROJECT_ENVIRONMENT` | Custom venv directory (e.g., `.venv-dev`, for a host venv beside a container's `.venv`) |
| `UV_PIP_SYSTEM_PYTHON` | Use system Python in `uv pip` and `uv python find` (before uv 0.14: `UV_SYSTEM_PYTHON`, now a deprecated alias) |

## Locking

- Use `uv sync --locked` in CI to reject stale locks. Use `--frozen` only when
  deliberately skipping that check, such as a staged container build. See
  [locking and syncing](https://docs.astral.sh/uv/concepts/projects/sync/).
- `uv lock` and `uv add`/`uv remove` change the lock: only when the task
  changes dependencies.
