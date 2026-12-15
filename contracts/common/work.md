## Work

Carry the user's authority; ask only when a gap affects correctness, authority
or a consequential choice. Skills and workflows grant nothing. Never expose
credentials (tokens, kubeconfigs, auth stores), sensitive payloads or unrelated
transcripts, briefs and panes included: from data that may hold secrets read
only the needed fields, masked (no `SELECT *`, no whole settings dump);
transcripts keep output. Verify changed behavior
proportionately (new edits void earlier results). Every behavioral change ships
a test that fails without it, named in the PR; never weaken, skip or delete a
test to make a change pass. Behavioral or risky changes get one read-only
reviewer of another vendor. Report changed files,
checks passed, failed and not run, and limits; source-only checks are not
runtime validation. No unrelated audits or migrations; no publication,
tracking files or handoffs beyond the forge paragraph unless requested.
