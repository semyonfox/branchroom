---
name: delete-comment
description: Use when auditing or deleting Branchroom code comments and updating the per-file comment baseline.
---

# Audit Branchroom comments

1. Use the second parent of the latest `Merge upstream main` commit to identify upstream Gitea paths. Work only on Branchroom-owned source. Skip generated code, vendored code, fixtures and migration folders. Leave applied migrations alone.
2. Delete comments that repeat the code or describe old behaviour. If a comment excuses a workaround, delete it and file an issue for the workaround when authorised. Group trivial follow-ups.
3. Keep short local decisions inline. Move longer explanations and decisions that span files into ADRs, with at most a one-line `ADR-NNNN` pointer at each relevant site. Use an existing ADR directory. If there is none, avoid creating one for a single entry. Always keep security, deploy safety, authorisation and data safety reasoning inline.
4. Keep licence headers, shebangs and tool directives. The linter exempts these and ADR pointers.
5. Mark new source files with `git add -N` so the checker can see them. Run `python3 tools/lint-comments.py --write-baseline`, then `python3 tools/lint-comments.py`. Check the baseline diff. Counts should fall as comments are removed. A net increase belongs in the same PR as the new comments so it can be reviewed.
6. Verify that the diff changes only comments, whitespace and linked documentation. Report counts for tautologies, stale comments, excuses and decisions, along with the lines shed and the comments still in the baseline.
