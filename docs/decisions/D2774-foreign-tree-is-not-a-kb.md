---
topic: data-plane
---

# D2774 — A code repository holding only a KB skeleton is not a KB

**Decision.** `kb.CheckForeignTree(root)` judges a tree foreign when its root holds
a code manifest (an exact file name of a fixed table: `go.mod`, `package.json`, ...)
and neither `instructions.md` nor `settings.yaml`; independently it reports
`ScaffoldOnly` when `data/` holds no concept page. It is read-only (`Lstat` and
`ReadDir`, no git, no write) and meant to run before `Open`.

**Why.** A code repository carrying a KB-shaped `data/index.md` was mounted and given
writes and pushes to its default branch. `Open` itself writes `.git/info/exclude`, so
the judgement cannot come after it. The KB root is the git root, so "the KB-shaped
folder is not the repo root" needs git; manifest names are deterministic and narrow.

**Alternatives rejected.** Parent work tree signal: needs git and flags a data dir under
a version-controlled home or monorepo. Treating Makefile, Dockerfile or CI config as
code signals: a KB repository legitimately has them.

**Consequences.** This is an accident guard, not a security boundary: any root
`settings.yaml` or `instructions.md`, even empty, makes a tree non-foreign, and a
symlinked `.md` under `data/` counts as a page (the walk follows no symlink). Anyone
who can write the repository can defeat it. A code repository whose manifest is not in
the table is a residual false negative; the table is extended by a one-line change.
