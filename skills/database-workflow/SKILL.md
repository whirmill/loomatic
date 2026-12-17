---
name: database-workflow
description: SQL and schema changes, migrations, query performance, PostgreSQL operations and Redis/Valkey data work.
---

# Database work

A migration file is code: implementing a feature can include writing and testing
it. Executing it against a database is a separate operation: establish the exact
target (host, database, environment) and carry existing authority; ask only when
the target or destructive scope is missing. Writes to production data (DML/DDL,
migrations, data-fixing scripts, Redis/Valkey writes) need explicit authority
from the user, the assignment or the project's instructions, which may allow or
forbid them; read-only diagnosis never authorizes them. Where agents reach
production, a read-only database role is the real control: the write credential
stays a deliberate grant.

## PostgreSQL

- Use `psql -X -v ON_ERROR_STOP=1` with an explicit connection; prefer `-At` or
  `--csv` for parseable output and never echo connection strings with passwords.
  A local Docker database: `docker exec <container> psql ...`. Harlequin is the
  user's TUI: suggest it, never run it.
- Plain `EXPLAIN` by default. `EXPLAIN ANALYZE` executes the statement, including
  invoked functions; use it only when execution is authorized and safe. A
  surrounding rollback does not undo sequence advances or external side effects.
- Inspect only the schema and plans that resolve the bottleneck; a routine query
  edit needs no database-wide audit. Distinguish measured results from hypotheses.
- Restores: without `--exit-on-error` `pg_restore` continues after errors, and
  `--clean` does not prove a clean target. Establish the actual target state
  before any retry; reset only a confirmed disposable target with authorization.

## Redis / Valkey

- Always select the database explicitly (`redis-cli -n <db>`) and scope keys by
  pattern; use `SCAN`/`--scan --pattern`, never `KEYS` on shared instances.
- Check `TYPE`, `TTL` and memory/eviction policy before reasoning about data loss.
- `FLUSHDB`/`FLUSHALL`, bulk `DEL`/`UNLINK`, `CONFIG SET`, `MONITOR` and `DEBUG`
  are operational actions that need explicit authority for the exact target.

## Operational changes

Verify the exact database, backup or rollback path and a readback appropriate to
the scope. Return changed queries/files, measured results, checks and any
execution boundary still requiring authorization.
