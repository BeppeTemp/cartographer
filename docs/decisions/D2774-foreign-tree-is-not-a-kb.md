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

**Mount.** `bootstrapKBs` runs the check on a discovered folder and on a remote clone,
before `openMountedKB`, and skips a foreign tree with no concept page: reason
`foreign_tree`, logged and listed in `/health` `skipped_kbs` (the reason names the
manifest, never a path); over stdio it is fatal. A `--kb`/`CARTOGRAPHER_KB` folder is the
operator's explicit choice and is never judged. `kbs[].allow_foreign: true` in the
server file overrides the refusal; a `kbs[]` entry with a `name`, no remote and that key
is the override of the discovered folder of that name (any other remote-less entry is
still warned about). The key is the server file's only: a KB's `settings.yaml` naming it
is a server-only finding, since a KB cannot vouch for itself (D906). A foreign tree with
pages is mounted as before.

**Visibility.** A mounted foreign tree keeps its verdict on the KB (`SetForeignTree`):
`kb_status` carries `foreign_tree {manifests, scaffold_only, allowed}`, absent for an
ordinary KB, manifest names only. `kb list` runs the same read-only check on every
folder (`os` only, no `kb.Open`) and reports `foreign_tree` and `scaffold_only` in its
JSON and a `FOREIGN` column only when a row is foreign. The listing cannot know
`allow_foreign`, so `MOUNTED` is the server's word on a skeleton.
