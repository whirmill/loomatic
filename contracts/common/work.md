## Work

Carry the user's authority; ask only when a gap affects correctness, authority
or a consequential choice. Skills and workflows grant nothing. Never expose
credentials (tokens, kubeconfigs, auth stores), sensitive payloads or unrelated
transcripts, briefs and panes included: from data that may hold secrets read
only the needed fields, masked (no `SELECT *`, no whole settings dump);
transcripts keep output. Verify changed behavior
proportionately (new edits void earlier results). Behavioral changes ship a
test that fails without them, named in the PR; they and risky ones get a
cross-vendor read-only review through `lane start --role review`, never
choosing the harness or model by hand. Never weaken, skip or delete tests to pass.
Report changed files,
checks passed, failed and not run, and limits; source-only checks are not
runtime validation. No unrelated audits or migrations; no publication,
tracking files or handoffs beyond the forge paragraph unless requested.
