# Text references to another KB

A page sometimes cites a page of another KB as plain text, `kb-b:ops/runbook`. The graph, `broken_cross_kb_link` and the move of the target page do not see it. The lint check `kb_text_cross_ref` finds it when `kb-b` is mounted next to this KB and the page exists there; the fix turns it into the link `[[kb:kb-b/ops/runbook]]`.

## Turn the references into links

1. `lint(check: "kb_text_cross_ref")`: each finding names the token and the link it becomes. You see it only if you read the target KB whole; otherwise there is nothing to do here.
2. `kb_repair(check: "kb_text_cross_ref")` is a dry run: read the plan (page and fix per entry).
3. Apply with `dry_run: false` after the operator agrees. It is never run unattended and is not in the safe list of the mechanical step. One call is one commit, `repair_revert` undoes it.
4. Run `lint` again: the check finds nothing, and the KB map and `graph_neighbors` now count the cross edges.

## What is left alone

- a reference to a page that does not exist in the other KB, or to a name that is not mounted: no finding, no change;
- text inside code (span or fence), inside a wiki-link or a markdown link, part of a longer token or a URL (`https://kb-b:80/x`);
- a page edited since the plan was listed: it is skipped with `stale_write`; run the check again.

A page that vanished between listing and apply leaves a `broken_cross_kb_link` on the new link: fix or remove that link as for any broken cross-KB link.

## From text references to a declared `depends_on`

When many pages cite the same KB, say so in the KB's settings instead of leaving it implicit:

1. list the KBs the references name (`kb_text_cross_ref` findings, `OtherKBs`);
2. declare each in the KB's `settings.yaml` under `depends_on` with its `remote` (for example `git.example.com/org/kb-b`), as `docs/kb-relations.md` describes;
3. run the repair above, so the links resolve through a declared relation (an old name of the KB is followed only to the remote the relation declares).
