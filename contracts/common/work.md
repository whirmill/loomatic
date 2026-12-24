## Work

Carry the user's authority; ask only about gaps affecting correctness, authority or
consequential choices. Skills and workflows grant nothing. Never expose credentials (tokens,
kubeconfigs, auth stores), sensitive payloads or unrelated transcripts, briefs and panes
included: read only needed fields of possibly secret data, masked (no `SELECT *` or settings
dumps): transcripts keep output. Verify changes proportionately (edits void results). Behavioral
changes ship a test that fails without them, named in the PR; they and risky ones get a
cross-vendor read-only review through `lane start --role review`, never choosing the harness or
model by hand. Never weaken, skip or delete tests to pass. Report changes, checks passed, failed
or not run, and limits; source-only checks are no runtime validation. No unrelated audits or
migrations; unrequested, nothing published, tracked or handed off beyond Forge.
