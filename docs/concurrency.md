# Concurrency, commits and git synchronization

## Writer boundary

Each mounted KB has one in-process mutex. Write tools acquire it for the
filesystem change and the associated git operation, so one server process is
the sole writer of that working copy.

Do not mount the same local checkout into multiple writer processes. Separate
clones can synchronize through the same remote, but high-contention
multi-writer operation is not a supported scaling model; partition KBs across
instances instead.

A cross-KB rewrite (`concept_move`, `concept_archive`: the links other KBs hold to a moved page) is a sequence of single-KB tool calls made after the origin has committed and released its lock: each KB's `cross_link_rewrite` takes only that KB's lock inside its own git wrapper, and the next starts after the previous returned, so no code of the rewrite ever holds two KB locks and it cannot deadlock with `concept_transfer`'s two-lock order. The origin is never undone because of another KB: a KB whose rewrite failed is listed in the result and keeps `broken_cross_kb_link` until `cross_link_rewrite` is called there (idempotent); a crash between the origin's commit and the follow-ups leaves the same state, with no journal.

A preview (`concept_batch` with `dry_run: true`, `Tool.Previews`) runs under the same lock and the
same write gate, but skips the pull and the commit of external changes, refuses a tree that is not
clean, and restores `HEAD` instead of committing: no commit, no push, no `log.md` line, no search
index change. Its audit pair is `read_only` with the resource `dry_run`. The previewed pages are on disk, and visible to readers that take no lock, until the restore.

A staged import (`import_session` `commit`) is one transaction and one commit held under the same
lock: the apply, the index regeneration, the write gate over the whole set and the commit run with the
lock held, so the session limits (`importSessionMaxOps`, `importSessionMaxBytes`) are chosen to keep that
time under the advisory process lock window (`processLockTimeout`, D155), the sync-in and the push, which
are network, excluded. Any refusal or failure, the gate's included, rolls the tree back to `HEAD` and keeps
the session, which is removed only after a commit that held. The stage actions (`begin`, `add`, `status`,
`abort`) take no KB lock.

`concept_batch` (D125) runs its whole multi-concept transaction under this
same single per-KB lock — it does not acquire a second one. Every operation
is validated and its content materialized in memory before the first byte is
written; if a write or the summary `log.md` entry then fails partway, every file the call already wrote (including any
implicit expanded-index stub a new directory triggered) and `log.md` are
restored to their exact pre-call bytes and mode before the error is
returned (the stub file is what is snapshotted, so the new directory is pruned with it). Unlike `concept_move` — which documents that a `rewrite_links`
failure leaves the already-applied moves in place — `concept_batch` never
leaves a partially-applied batch on disk (and the search indexes follow the
files, D245, so they never see one either): callers
observe either the complete batch or the exact pre-call KB state. `concept_expand` follows the same rule on a smaller scale: it reads and rebases the concept first (CRLF content included), writes `<id>/index.md`, then removes `<id>.md`, and removes the directory it created on any error, so a retry never answers `already_expanded` for a concept that is still flat. `map_update` computes the retitled `index.md` before it writes `_map.md`. The curated
index entries a batch asks for (`index_entry`, D714) are part of that: they
are written last, and a failure restores the indexes already patched before
the files and log are rolled back. It does
not open a nested git commit; a rolled-back call also leaves no commit,
since `gitWrap` only commits after the handler returns success.

**A handler that fails after writing leaves nothing behind** (D1549). When a wrapped write returns an
error (a Go error or an application error) and the working tree was verifiably clean before the handler
ran, `gitWrap` restores the tree to HEAD under the lock it already holds: tracked changes reset,
untracked files the handler created removed, ignored files kept. Without it, the half-done state (applied
moves, rewritten concepts) was committed by the next write as `external changes`, outside the write gate.
If the pre-commit of external changes failed, or a conflict is open, the tree is not provably clean and
nothing is discarded. A handler whose work succeeded and whose commit failed fails the call too (#2190), never
a success without a commit: on a tree that was clean before the call it is restored to HEAD (when a foreign
`index.lock` refuses the reset, `gitx.RestoreWithoutIndex` rewrites the files from HEAD's blobs without the
index), and the error holds git's own text, which names the lock file and the remedy. The restore waits
for the lock to clear for up to `gitx.IndexLockWait` (3 s), then resets as usual; a lock that outlasts the
wait leaves the files, and the KB remembers those paths with a fingerprint of their content (in memory):
the next write discards each one still unchanged (`KB.DiscardLeftovers`, before the "external changes"
commit) and logs a line, so a write answered "not saved" never reaches HEAD without the gate (#2241); a path
edited since is a genuine external edit and is committed as such. A restart forgets the remembered paths.
The `git add -A` that stages a commit waits the same way: when git refuses it on an `index.lock` that clears within `gitx.IndexLockWait`, it is run again (polling `gitx.IndexLockPoll`), so a lock a scanner holds briefly on Windows does not fail the write (#2776); a lock that stays gives the same error.
While a remembered path is still held by the lock, nothing sweeps it in (#2254): `KB.CommitOpAs` (every commit
site: writes, external changes, repair, moves) discards the leftovers first and refuses with
`ErrLeftoversPending` while any remain, `gitWrap` refuses a write before its handler runs (a failure on that
tree would go unrecorded), and the "external changes" commit is skipped. A retried discard that fails again
records its paths too. `concept_transfer` and `artifact_move` refuse the same way, and so do the two other
commits of the whole tree (`FinalizeConflicts`, the reserved-file auto-resolve). Writes are refused until the lock
is gone, as a commit failing on the lock is; a record whose restore fails with no lock held (a symlink) is dropped
with a log line, since it would never clear (a file held open on Windows is kept: it heals on its own).
The next write after the lock is gone succeeds. On a tree that was not provably clean the changes stay uncommitted and the error says so. When the restore itself fails (e.g. a foreign `HEAD.lock`), the answer is worded from the tree as it is (`leftNote`): a clean tree gets the "back at its last commit" note and the leftovers record is dropped; files left are named KB-relative.

`concept_transfer` (D760) and `artifact_move` (D782) are the two writes that hold **two** KB locks, and with
`git_conflict_resolve` (one KB: it takes the KB lock itself and finalizes merge, commit and push of the
conflicts it settles) the only write tools that do not go through `gitWrap`; the first two run the one transaction in `twokbmove.go`: it takes the git lock of the
source and of the target itself, in one global order (the KBs' root paths, whichever
side is the source), so `A → B` and `B → A` running together cannot wait on each
other. Inside both locks it syncs both KBs, writes and commits the target, then
writes and commits the source, then pushes both. A failure of the second step
leaves a revert commit on the target, never a reset. `artifact_move` is the same
for skills, hooks, agents, mcp servers and templates.

## The advisory KB lock

Inside one server process, git operations are serialised by a per-KB mutex. That mutex is blind to
any **other** process, and `cartographer import` is exactly that: a separate process writing into the
same directory the sync loop manages. Two processes interleaving git operations on one index corrupt
it, so both take an **advisory lock file** (D155), `.cartographer.lock` in the KB
root (dot-prefixed, so every walker already skips it, and excluded via `.git/info/exclude` so it can
never dirty the working tree).

The kernel lock is the only authority:

- **a busy lock is never reclaimed.** While the flock is held its holder is alive by definition; the
  pid recorded in the file is only text for the `LockHeldError` message (it can be a pid from another
  user or namespace, or not yet written). Nothing removes `.cartographer.lock`: a waiter that did so
  created a second inode and both processes held "the" lock. A crash needs no reclaim — the kernel
  drops the lock with its holder;
- the **server waits** for a bounded window and then proceeds under its mutex alone, reporting the
  condition: a lock held by something else must not stop Meridian from writing;
- **`import` fails fast**, naming the holder and how to stop it. An import is an operator action at a
  keyboard, and a silent ten-minute block is worse than an error. `--dry-run` writes nothing and never
  takes the lock.
- **a holder never waits on itself.** `import` keeps the lock for its whole run and commits through the
  same path Meridian uses; a KB that already holds the lock goes straight to the write instead of
  polling its own lock until the timeout.
- **contention waits, a failure does not.** Only "someone else holds it" is polled until the timeout;
  any other error from the lock call comes back immediately, naming itself, instead of costing a full
  wait and then reporting a holder that does not exist.
- **a leftover `.git/index.lock` is cleared once, at server start.** A git killed with the server
  (crash, power loss, `kill -9`) cannot remove its own `index.lock`, and every later commit would fail
  on it. Right after the start-up sweep of temp files, and only when the server can take the lock
  without waiting (`KB.RecoverInterruptedGit`), nothing of this server runs git in the clone, so a lock
  found there is a leftover: it is removed and logged with its path and age. The path comes from
  `git rev-parse --git-path index.lock`, so a linked worktree or a `.git` file resolves to its own git
  dir, and a folder that is not the root of its own repository (git's top level is not the folder
  itself, as with an empty `.git` inside a larger repository) is left alone. When another process holds
  the KB nothing is removed and one line on stderr says a lock exists and the check was skipped. A lock
  that appears **later** is never removed by a write (it may be the operator's own git): the write fails
  and its error names the file and says to remove it if no git process runs in that clone, whichever git
  command met it, the sync's rebase included (git words that one "could not detach HEAD", which is not a
  conflict). A commit killed by its 60 s timeout still removes its own lock (`clearKilledCommitLock`).

**Git's maintenance takes its turn under the same lock.** No git command of the server starts
background maintenance (`maintenance.auto=false` on every one): the detached run outlives its command,
works outside the lock, and overlapping repacks break a rebase and can lose objects. The server runs
`git maintenance run --auto` itself, in the foreground and under the git lock, after a push: in the
push worker once the callers waiting for the push are released (skipped while another push is
pending), and inline for a KB with no remote or no debounce. Git decides whether anything is due. A run
is bounded at 2 minutes; after a failure it is logged once and not retried for an hour, and an
`objects/maintenance.lock` older than 24 hours (left by a killed run) is removed first (D100046).
A shutdown or an unmount ends a run in progress before it flushes: `SIGTERM` to its process group, so git
removes its lock, then `SIGKILL` to what is left (on Windows the tree is killed), and waits for it to end.

The exclusive lock is `flock(2)` on Unix and `LockFileEx` on Windows
(`internal/kb/lockfile_unix.go`, `internal/kb/lockfile_windows.go`). Windows byte-range locks are
mandatory rather than advisory, so the Windows side locks a **single byte far past the end of the
metadata**: the contending process must still be able to read the pid, timestamp and command line to
name the holder.

**Network git commands are all bounded.** Every `internal/gitx` command that talks to a remote (clone, ls-remote, fetch, push, the probe's shallow fetch) is built by `netCommand`, which kills the whole process group on cancel and sets `WaitDelay`; hand-building one let a deadline kill only `git` while `git-remote-http` held the pipe open. A bootstrap clone has no deadline: the remote has one minute to answer before it (`gitx.AwaitAnswer`), and during it git's low-speed limit (http(s), five minutes) and ssh keep-alives bound the silence (D100031). After `Fetch`, `SyncIn` and the `SyncOut` retry rebase locally (`RebaseOntoAutostash`): one network round-trip, none under the KB git lock outside the fetch deadline. A rebase or pull that exits 0 but whose autostash re-apply conflicts leaves paths unmerged with markers: `RebaseOntoAutostash` and `PullRebaseAutostash` check `UnmergedFiles` after a clean exit (an unreadable index is an error, not a pass), put the branch back at its pre-rebase commit, apply the autostash entry (identified by `refs/stash` having moved, not by its subject) back, drop it only once that succeeded, and return the same `RebaseConflictError`. When the clone cannot be put back (the apply fails, the pre-rebase commit or the entry is unknown) they return `gitx.ErrUnmergedLeft`, which names the stash and the `git stash apply <sha>` that recovers the edit; the stash is never dropped and the index is reset to the pre-rebase commit when it is known.

**A remote URL's credentials never reach error text.** `gitx` names a remote in its errors (clone, ls-remote, the probe, fetch, pull, `remote add`) and in the bootstrap and `kb`/`setup` messages only as `gitx.RedactRemoteURL` renders it (userinfo, query and fragment dropped, as `kb_status` shows it), and `RedactRemoteText` scrubs the raw URL from git's own output (`RedactRemotesText` does it for several remotes at once: the fetch and the push URL of a remote, and every remote of a clone); the Meridian log and an agent transcript therefore never hold a `https://user:token@host/...` remote. A git command run in a KB's clone (push, pull, fetch, ls-remote, and every `runGit` call) that fails has its output scrubbed of the credentials of every remote the clone has, whatever the command named it by (`origin`), in one pass over the text as git wrote it (the credential of one remote is never cut by the replacement for another, and stretches that overlap go as one), the output of a command that hit its deadline included: the whole URL, then each userinfo part (a token-only user, a password, its percent-decoded form and the tails git echoes when the password holds `@` or `/`), so `LastError`, `sync_status`, `/health` and the logs hold none of them. When a remote does not say where its password ends (an `@` after the first `?` of a value cut without parsing, or in the query or fragment of a URL that parses, so also `https://host/kb.git?mail=a@b`), it is not shown: messages and `remote_url` read `[remote not shown]` (in git's output also the echo without its userinfo, query included), and two such remotes are the same only when written the same.

**An in-progress rebase makes sync refuse.** When `.git/rebase-merge` or `.git/rebase-apply` exists
(a real rebase, or an orphan autostash an aborted `pull --rebase --autostash` left behind), `SyncIn`/`SyncOut`
detect it first and return an error that names the remedy, where git's own *"there is already a
rebase-merge directory"* names none: `rebase --continue`/`--abort` for a real rebase, or the
`stash list` inspection followed by removing the directory for an orphan autostash. **Detection plus
instruction, never automatic deletion**: the directory may hold a real operator rebase, or an
autostash holding the only copy of uncommitted work, and deleting another writer's state is not the
server's call. While a state is there `kb_status` and `sync_status` say `failed`, also right after a
start; the server's own rebase, while it runs, is not reported. The command names the
clone's folder: a tool shows it to a token that holds the whole KB; any other reads the KB's name and that
the operator has the command in the server log, where the server writes it when it answers so. Every other
git error these texts quote (a diverged branch, the index lock) does the same with the folder: a token on the
whole KB reads it, any other reads the KB's name in its place.

**The rebase the server started is undone.** Whatever git printed, a failed rebase of the sync is ended
with `git rebase --abort`, which gives back branch, commits and uncommitted edits, when the open state is
proven the server's: its `orig-head` and `onto` are the two commits the server started with, and the
state folder records the flag the server's rebase starts with (`--no-rerere-autoupdate`, as the file
`allow_rerere_autoupdate`), which a rebase started by hand lacks; the sync then logs git's error and
retries. Those commits are also written to `cartographer-rebase` in the git dir, so a start after the
server was killed mid-rebase undoes it too (after removing a leftover `index.lock`). The rebase runs
where git finds the repository, so in a KB that is a folder of a larger one the marker, the state and
the abort share the top level's git dir and a failed rebase there is undone too. A state that does not
match, has no marker, was started without the flag or holds only an autostash is never changed
(D100047, D100056).

## The advisory client lock

The client side has its own advisory lock, for the same reason and with a different scope:
`.cartographer-client.lock` in Compass's target directory, taken by every path that
read-modify-writes the lockfile or `.cartographer.yaml` (`sync` and `upgrade-repair`, which load
the config only after taking it, `connect`, `reconnect`, `disconnect`, `doctor --repair-hashes`, `paths set|unset|ignore`,
`approve`, `client`, `workspace bind|unbind`, `kb rename`, `kb unmount`, `service` opt-outs). A command loads after taking the lock, never before (`withClientConfig`). The concurrent writers are separate
`cartographer sync` **processes** — the session-start bootstrap hook starts one per agent session —
so the lock keeps one process from overwriting another provider's lockfile entry (D172). It is an
`flock` on unix and a `LockFileEx` byte-range lock on Windows, released on every exit path, with a
bounded 30s wait that fails naming the file rather than proceeding. Details and the surrounding order of operations: `sync.md` §The client lock.

## How changes land

A change lands in the KB through the single writer: there is one way to write (D903): every successful write tool (all but the three that run their own
transaction, above) is wrapped by `gitWrap` and
produces one commit per logical operation, on the branch currently checked out in the KB clone,
whatever the configuration. No setting turns the commit off; the only KB that does not commit is
a folder that is not a git repository. Multi-file operations are committed together, individual
file replacement is atomic, and Cartographer creates no working branch, opens no pull request,
talks to no forge and never merges into `main`: it pushes to the KB's branch itself, and the review
that matters happens before the write, in the lint gate, `commit_gate`, the token roles and the
audit trail, with every write a revertible commit. Repository review policy belongs to the remote
hosting workflow, and a remote that protects the branch Cartographer writes to is answered in
§Remote synchronization.

Each commit names the writer as author and committer (D904, D950). With `git.identities_only` off, that is the request's
`Cartographer-Author` header, else the identity configured for the KB in the server file
(`git.identities`), else, on a local server, the git identity of the user running it (a KB with a remote and none is refused, D1974), else the token (`<token id> <cartographer@<host>>`). A forge with a membership push rule checks the
committer too, so it is the writer, not Meridian; the instance that recorded the commit is in a
`Cartographer-Host` trailer, and a write's message ends with a `Cartographer-Token: <token id>`
trailer, both appended by Meridian. A call that commits to two KBs (`concept_transfer`,
`artifact_move`) gives both commits the writer of its header; without one each KB's own configured identity applies. A commit that is not a write (the `external
changes` commit, a sync merge, conflict resolution) is by the KB's configured identity, else the
server. With `git.identities_only` on (D100059) only the configured identity applies, each KB's own in a call that commits to two. A sync that rebases local commits onto the remote gives each its author back as committer
(`gitx.RealignCommitters`). Format and validation: [control plane](control-plane.md).

A KB syncs exactly when it has a remote, and that branch must be the KB's **canonical branch**:
the `branch` of the `settings.yaml` committed on the remote's default branch when it sets one
(D335, D903), otherwise the remote's default branch (D264). `branch` lives only in that file, never
in Meridian's `kbs[]`, because it is a decision of the team that owns the KB, the same for every
server that mounts it; and it is read **only from the default branch**: the working copy's file
is ignored, so a change of `branch` committed on any other branch has no effect until it reaches
the default one. A failure to read that file is never read as "no `branch`": a git error is a sync error, and a file that does not parse but carries a top-level `branch:` key refuses writes until it is fixed on the default branch (a parse error without the key is ignored). Without the key, Cartographer asks the remote on every sync (`git ls-remote --symref`, and
re-points `origin/HEAD` at the answer, since the one `git clone` wrote is never
refreshed by a fetch; `kb create --remote` and `kb attach` set `origin/HEAD` at once, from the remote's advertised `HEAD` on any git version, or at the branch their first push creates on an empty remote, never at the KB's own `branch` override, D2735); when the remote's `HEAD` names a branch it does not have —
a self-hosted bare repository initialised with `master` and then pushed `main` —
the canonical branch is `main` if the remote has it, and unknown otherwise. Cartographer never
deletes a branch on the remote, never overwrites one (a push is always a fast-forward) and never checks out a different branch in the
clone, except the lossless switch of `SyncIn` (below). The single exception to creating none is the first push of a KB to an **empty** remote,
which creates `main` with upstream tracking; like the creation of a configured branch below, it is only for a branch never published to that remote. A KB made for an empty remote by
`kb create --remote` is pinned to `main` and given its initial commit; a server never does that by itself (D906).

With `branch` set, the remote's default branch plays no part for that KB beyond holding the
file: the configured branch is the only one pulled and pushed, and the first push creates it on
the remote, with upstream tracking, when it is missing — on an empty remote as on one that already
has other branches. No other branch is ever created. A fresh clone is checked out on it (tracking
it when the remote has it, branched from the remote's default branch otherwise); an existing clone
is switched only by the sync, and only when that loses nothing (below). A server's `kbs[].branch` takes the place
of `branch` for that server (D1093). A name git would not accept is a finding in the file and never a branch.

**A KB holds files, never repositories.** A directory carrying a `.git` of its own is a nested repository: the
Meridian's git never looks inside one, and its commits never record one. Three rules (`gitx/gitlink.go`):

- every git command of Meridian runs with submodules ignored, ahead of the repository's own configuration:
  `diff.ignoreSubmodules=all`, `submodule.recurse` and `fetch.recurseSubmodules` off, and `core.fsmonitor=false`
  (command-line configuration reaches a child git process too, so a nested repository's fsmonitor is not run
  even by a command that does look inside);
- the server's commits do not depend on the user's commit-time configuration: `commit.gpgsign=false`, `push.gpgSign=false` and an empty
  `core.hooksPath` ride in the same configuration, so a global signing setting or hook cannot block or fail a write
  from a service with no terminal. The override is command-line configuration, so it also wins over a KB's own
  `.git/config`: the server owns its clones, and per-KB hooks and signing are not supported on server commits. `git commit` is stopped after `gitx.CommitTimeout`, and the `index.lock` its SIGKILL leaves (newer than the commit's start; an older one is someone else's and is only named in the error) is removed so the next write does not fail on it. Signing the server's commits
  is not supported (D1975);
- a commit never records a gitlink (index mode 160000). The staging of a write leaves a change to one out, and a
  working tree that holds a nested repository new to the history makes the commit fail whole with
  `refusing to record a nested git repository (gitlink): <path>` (`gitx.ErrGitlink`): nothing is committed, the
  index keeps no trace of it, and every later write fails the same way, as a failed commit (`sync_status` is `failed`, with the
  path in `last_error`), until the nested `.git` is removed. Every commit path holds to it: `Commit`, `CommitPaths`, and the
  staging the write gate previews;
- a gitlink the history already holds is left alone: it is kept out of `git add -A`, the one command that looks
  inside it whatever the configuration says, so its pointer is never updated and its repository never
  inspected; removing its folder is recorded as any removal. A gitlink the other side of a merge brings is part
  of finishing that merge.

Each commit subject is `<tool_name>: <resource>`, so the history of a KB is
readable as an audit trail. The resource is built from the arguments that
identify what the write touched: `path` for the artifact tools, `concept_id/path`
for the asset tools, and otherwise the first of `id`, `name`, `source_id`,
`contradiction_id` present in the call. A tool invoked with none of them commits
as the bare tool name.

There is no pull-request flow: a `git_profile: server` (in a KB's `settings.yaml`, a `kbs[]` entry or Meridian's `git:`
block) or a `kbs[]` entry that sets `git_branch` keeps the KB from mounting, and the message says to unprotect the
branch or set `branch`.

## Remote synchronization

Every git command Cartographer runs gets `LC_ALL=C`, over the process environment and any per-KB
variable: outcomes such as "nothing to commit" or a rebase conflict are recognised from git's English
messages, and a git built with translations prints them in the user's locale.

The repository is always the one the command names with `-C`: the variables that pin another
(`GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`,
`GIT_COMMON_DIR`, `GIT_NAMESPACE`, `GIT_PREFIX`) are dropped from the inherited environment, and only a
per-call variable can set them (the temporary index of a path-scoped commit). File names handed to
`add`, `reset`, `status`, `log` and `ls-files` are literal (`--literal-pathspecs`): `img[1].png` is that
file, never a glob. Refs and branch names follow `--end-of-options`, remote names `--`, so a name that
begins with `-` is a name.

A KB with an `origin` remote syncs; one without never contacts anything (D903). The two timings
below are constants, not settings: a 30s freshness window and a 3s push debounce.

The server remembers git's answers about the clone of a mounted KB that depend only on its files:
whether it is a repository, the remote's address, a commit and whether a ref exists, the commits
ahead and behind, the current and the remote's default branch. An answer lasts while the files
behind it (`.git/HEAD`, `config`, the refs asked about, `packed-refs`, and for the counts `shallow`
and `info/grafts`) keep the same content, so a change made in the clone by hand is seen at the next
call. A failure of git is never remembered. Git is always asked for a worktree or a submodule, a
reftable clone, a `config` with an `include` or `includeIf`, `extensions.worktreeConfig` or
`refStorage`, a symbolic branch, a remote defined under `.git/remotes` or `branches`, replace refs
(for the counts), and a file that is a link, unreadable or over 64 KiB; also to check that a
repository opens and which address a push goes to. What git reads outside the clone is not
watched: a global `insteadOf`, a remote of the global configuration or a changed owner of the
folder show after a restart or a change in the clone's configuration. A fetch or a push always
lets git resolve the address itself (D-new-git-answers-remembered).

1. `SyncIn` fetches and runs pull/rebase/autostash before a write. A freshness
   window of 30s skips repeated fetches in a burst. A read-only tool
   never waits for it (D258): when the window has expired it is served at once from the
   local clone and starts the same refresh in the background, one per KB at a time, under
   the same KB lock, and at most four in the whole server: a queued one takes its place before
   the lock and holds nothing of the KB meanwhile, so writes, unmounts and the stop do not wait
   for it; what that refresh pulls is visible from the next call on, and a
   failure there is non-fatal. Every fetch is bounded (15s, plus the separately bounded `core.sshCommand` probe (5s plus a 1s pipe wait) that runs before the deadline and is skipped when `GIT_SSH_COMMAND`/`GIT_SSH` is set; on Unix the whole git process
   group is killed on expiry, on Windows git is killed and `WaitDelay` bounds the pipes).
   A push is bounded the same way (60s plus that probe, `gitx.PushTimeout`) and a timed-out push is not
   retried: `SyncOut` fails at once and the commit waits locally for the retry below. No
   git command prompts for a credential (`GIT_TERMINAL_PROMPT=0`, ssh in batch mode,
   D1004). After a failed fetch reads skip the fetch for 60s, so a remote
   that is down costs one bounded fetch rather than one per call; a write still fetches,
   synchronously (D237). When that fetch fails, the write proceeds only if `HEAD` has no
   commit missing from `origin/<branch>` — the base is as current as the last successful
   fetch left it: it commits locally, its push is deferred, the state becomes `degraded`
   with `last_error` starting `fetch failed, writing on local base`, and the write
   response carries that warning. With unpushed commits, or no tracking ref to compare
   against, the write still fails. The next successful sync clears the state and rebases
   any fork a colleague's push created meanwhile (D311).
2. The write and local commit run under the same KB lock.
3. `SyncOut` queues a push 3s after the last write (a burst of writes is one push).
   Sync-sensitive operations and graceful HTTP shutdown flush pending work. On a platform
   that freezes an idle instance — Cloud Run, which sets `K_SERVICE` — a debounced push would
   be stranded until the next request, so every push is made before the write returns, with no
   setting to turn on (D903).
   A commit that did not leave (an outage, a stop before its push, a commit made by hand in the
   server's clone) does not wait for a write: the refresher of the push health (below) calls
   `KB.RetryPush` for every mounted KB where something may be waiting (not for one with no
   repository, no remote or nothing ahead of its tracking ref, unless its stored state is `failed`
   or `degraded`), so a restart pushes at its first pass; over stdio, which
   has no push health, `StartPushRetry` calls it for the one KB served, at the same period and
   only while the session lasts. It waits two
   minutes after a push that failed and an hour after one the remote refused (protected branch,
   rule, identity, credential), which is asked again because whoever lifts it does so on the
   forge. It schedules nothing with a push already pending or running, nothing ahead (a branch
   with no tracking ref counts as ahead until a push succeeds), a conflict open, a rebase in
   progress, unmerged paths or a failed commit as the last failure, which the next write settles
   (D100025).
4. A rejected push retries through fetch + pull/rebase + push, with bounded
   backoff; automatic force is never used. What the retry pulls takes effect as
   after a sync: a changed `settings.yaml` is re-read and `OnSyncIn` runs. A push the remote refuses because the
   branch is protected (GitHub `GH006`, GitLab "protected branches", or a
   `pre-receive hook declined`, matched on the wording, not tied to a provider) is
   not retried: `sync_status` is `failed`. It is reported as a protected branch
   (`last_error` says to unprotect the branch or set `branch`) only when the remote's
   reason names one (`gitx.NamesProtectedBranch`); any other decline is a refusal by the
   remote's own rules, with its reason quoted, naming `kb reauthor` and the branch
   protection as the ways out (D100011); the write itself stays committed
   and safe in the clone, and the response carries the same warning.
   Whatever the remote printed and an error quotes (`last_error`, the `Git said:` tail, a remedy's quote) is bounded by `gitx.BoundRemoteText`: ANSI escape sequences are dropped, a carriage return ends a line, any other control character becomes U+FFFD, format characters (bidirectional controls, zero-width, tags) are dropped, a line is cut at 200 runes and the whole at 1 KiB. Credentials are redacted before the cut. The live stderr of a clone gets the same per-line treatment. Classification (protected branch, identity, permanent refusal, remedy) runs on the whole redacted output (`gitx.RemoteText`), and `sync_status` keeps the remedy decided from it, so a long banner does not hide the refusal.
   The identity cause is named when the remote's own output names authorship or identity (`gitx.IsIdentityRejection`), or, for a bare decline (only the generic `pre-receive hook declined`, `gitx.IsBareHookDecline`), inferred when the unpushed commits carry the server's fallback identity and none is configured (D2157, on D1063); that message says it is inferred, and the doctor's `Remedy` says "the remote gave no reason; identity is likely (see sync_status)". A decline with a reason of its own that names a protected branch (`rejected by policy: protected`) stays a protected branch quoting it (#2151); one whose reason names none (`author not a member: …`) is worded as a refusal by the remote's own rules (`gitx.NamesProtectedBranch`, #2875): it quotes the reason and names both ways out, `cartographer kb reauthor <kb>` when the rule is about the author, the forge's branch protection otherwise. The `kb create` first-push hint follows the same classification.
   The other refusals no retry changes fail the same way, after one attempt, with a one-line remedy quoting the
   remote's line (`ErrPushRefused`, `gitx.PermanentPushRejection`): a credential without write access (HTTP 403,
   `Permission to … denied`, a read-only deploy key, GitLab's `not allowed to push code to this project`, Gitea's `permission denied for writing`), a credential the remote rejects (`Authentication failed`,
   HTTP 401; check the token or credential helper for this forge) or that git has none of to offer (`could not read
   Username`; configure a token or credential helper, or use an ssh remote), a repository rule or required signature (GitHub `GH013`,
   `repository rule violations`; Cartographer does not sign commits), a file over the size limit (`GH001`) and a server-side hook that declined. A bare HTTP 403 (it can be a rate limit), a `[remote rejected]` for a
   lock, a ref update or an internal error, a network error, a timeout or a non-fast-forward is still retried.

The background repair runs of all KBs (startup, daily, after a pull) take a slot of one limiter of `MultiKBServer`, NumCPU/2 wide, and the first run of each KB is offset by its name; a write, the write gate and `kb_repair` never wait for it.

A push that stays `failed`, or commits unpushed for more than a few minutes, are not left to the agents that read `kb_status`: `/health` carries them per KB, from memory, filled by one background refresher of `MultiKBServer` (four readings at once, a new pass 15 s after the last ends; `docs/deployment.md` §Observability), and `status`, `doctor` and the tray show them (to a caller that may read the whole KB).

`sync_status` is the authoritative read-only view of replication: it reports
whether the KB is not a git repository (`disabled`), has no remote, a push is pending, the latest
commit/push failed, or writes are blocked (`degraded`), together with the best
available ahead count. A failure ends
after a push succeeds, or when nothing is left to push (a push by hand) and the clone has no
unmerged paths; a failed commit is not ended this way. Offline writes remain local-successful;
in debounced mode their response reports `pending` because the later result is
not yet knowable.

Before its pull, `SyncIn` compares the checked-out branch with the
canonical branch. An empty remote has nothing to pull and the sync succeeds. A
different branch is refused with `ErrBranchDiverged`: the state becomes `degraded`,
the write is not performed, and `last_error` names the clone, both branches and the
recovery — merge the stray branch into the default branch on the remote, or check
out the default branch in the clone, then restart. With `branch` the
recovery is to check out the configured branch in the clone, or change the key on the
default branch; with Meridian's `kbs[].branch` (D1093), which wins over the KB's `branch`,
to check it out, or change or remove that key; a configured branch the remote does not have yet is not a divergence,
there is just nothing to pull. Before refusing, `SyncIn` tries to switch the clone to the
effective branch itself (D1093), whichever the source: it does when HEAD is on a named
branch, the working tree is clean and nothing is unpushed on it (a branch never pushed counts as
unpushed, except the branch a live branch change is leaving when it holds no commit of its own), and the target can be built without merging, resetting or deleting anything: the local
branch, else `origin/<branch>`, else a new branch from the remote's default branch. It logs one line and goes on with
its pull. When it cannot, the state is `degraded` and `last_error` ends with the reason
(uncommitted changes, N commits unpushed, no branch to create it from). Other divergence is never repaired
automatically, since merging two histories is the operator's decision. Reads keep
working from the local clone (their background refresh logs the error). `SyncOut`
repeats the guard for anything that bypassed `SyncIn` (the freshness window, a
checkout changed in between): it pushes only a branch the remote already has, or
`main` to an empty remote (or the configured branch, `kbs[].branch` included, which it creates), and
otherwise leaves the commit local and reports the same error. `sync_status` shows
`branch` and `remote_default_branch` side by side, with `branch_source` saying
whether the canonical branch comes from `server` (`kbs[].branch`), `settings` (the KB's `branch` key) or from the `remote`;
the next sync that finds the clone back on the canonical branch clears the
`degraded` state.

Without a remote, synchronization is a no-op and local commits still work.

**A rewritten remote is not a divergence.** A person who removes something from the history and force-pushes
must not get it back from the server. The clone records the last tip of the branch known to be on the remote,
in the private ref `refs/cartographer/published/<remote key>/<branch>` (never pushed; the key is a hash of the
normalised origin, so another remote starts with no record). The record is taken before every fetch and after
every push that succeeded. Before any pull or push, a tip that no longer descends from it, while `HEAD` still
holds published commits the remote lacks, is a rewrite:

- **nothing waits to be pushed**: the clone is realigned with `git reset --keep`, uncommitted edits stay, and one
  log line says how many published commits are gone;
- **commits wait**, or git cannot realign (an edit on a file the rewrite changed, an open merge): the KB stops.
  Nothing is pushed, writes are refused, reads work from the clone, and the state is `degraded`. The operator's
  error gives three commands: read what waits (`git log -p <record>..HEAD`, looking for the removed data), keep
  it (`git rebase --onto origin/<branch> <record>`) or drop it (`git reset --hard origin/<branch>`). Any other
  caller reads no command and no path. The server does not replay the waiting commits by itself: one may carry
  the removed data again;
- **a published branch is no longer on the remote**: the KB stops too, and the branch is not created again.
  Create it on the remote, or publish the clone's copy with its whole history with `git push origin <branch>`.

The stop ends by itself at the next read or write once the clone no longer mixes the two, or within the hour
with neither; no restart. A push names the tip it expects (`--force-with-lease`, only when that tip is an
ancestor of what is pushed), so a branch deleted or moved since the last sync is not overwritten or recreated.
Rewrite while nobody writes (a write accepted just before waits on top of the removed commits), and only with
every server of the KB on a version that does this: an older one sends the commits back.

**A realignment is not an erasure.** The removed commits are in no branch and no tool serves them, but git keeps
them on the server (reflogs of `HEAD` and of `origin/<branch>`, `ORIG_HEAD`, unreachable objects) until its own
expiry and maintenance, weeks or months. The branch the KB used before, stashes, the free pages of the search
index, the audit log, backups and other clones are not touched.

## Conflict registry

A git merge conflict is recorded in the conflict registry: a rebase conflict is aborted immediately. Reserved files (`log.md`, `index.md`,
`_map.md`, `_archive.md`) are not concepts, so Meridian reconciles them itself
(D311):

- `data/log.md` carries `merge=union` in the KB's committed `.gitattributes`
  (written by `Init`; a KB that lacks it gets it in a separate
  `chore: set merge=union for data/log.md` commit after its first successful
  sync in a process), so two concurrent `log_append`s merge into both entries.
- A conflict whose files are **all** reserved is settled in place by the pull
  (in `SyncIn` and in `SyncOut`'s retry): one merge commit of the
  remote SHA with `log.md` and a curated `index.md` (the root's, or a map's without
  `index: generated`) set to the union of both sides, and the other structural
  files — a generated `index.md` included, which the next write regenerates — to
  the remote's version (D311 amendment). An expanded concept's `index.md` is its body, a
  concept: its conflict is registered, never auto-resolved.
  The write goes on as if the pull had succeeded.
- The union of a curated index keeps one line per page, here, at finalization and
  for the `union` strategy. An entry is a list item that opens with its only link,
  to a page of this KB (and `#section`), outside code and HTML comments;
  everything else is left as the union wrote it. So is every line of a page that
  either side or the merge base lists more than once, and of a page with a wrapped
  entry (a line right after it that is no heading or list item, or an indented one
  after it, blank lines apart or not). The line that stays is chosen whichever side is local: one the
  merge base has not, then the longer, then the first in byte order (line,
  heading, trailing blanks). A line left out is logged, and both sides stay in the
  merge commit's parents. An index that git merged without a conflict is not
  touched.
- A reserved file that conflicts **alongside** a concept stays out of the
  registry; the write's error names it, and it takes the same automatic
  resolution when the concept conflicts are finalized.
- A reserved-only conflict Meridian could not settle is registered with
  `kind: reserved` and its path as `concept_id`; `git_conflict_resolve` accepts
  `union` (only `log.md` or `index.md`), `ours` or `theirs` for it, never `edit`.
- Any other conflicting file (a skill, a template, an expanded concept's asset,
  `instructions.md`, `settings.yaml`, `paths.yaml`) is registered with
  `kind: artifact` and its path as `concept_id`, whether or not a concept also
  conflicted, with `ours` or `theirs` (D1563). The write's error names the files
  and never promises a tool for something that was not registered. The one
  automatic exception is `settings.yaml` when every unpushed commit touching it
  is the server's own realign commit (subject `settings: realign settings.yaml`):
  the pull takes the remote's file, realigns it again on top and no conflict is
  registered (`D2732`); a hand edit keeps the conflict,
  whose refusal then says `theirs` keeps the remote file.

An entry is used only when it names a file of the KB, with the `concept_id` and
`kind` of that path: a clean relative path with `/` separators, outside `.git`
and `.cartographer`. On Linux and macOS a `\` is part of a name.

While a merge the server did not start is open in the clone (`MERGE_HEAD`),
nothing is rebased: the sync fails and its status says so, until the merge is
committed or aborted.

No message hands the agent a git command, except the operator steps of a
conflict no entry can express, which `git_conflict_resolve` prints. For conflicting concept files the
server records local/remote SHAs in
`.cartographer/conflicts.json` and marks the working copy's concept
`status: degraded`.

While the registry is not empty, `gitWrap` refuses every write after the sync step, whatever the `SyncIn` freshness window says (inside the window the sync is skipped and finds nothing, and the commit's `git add -A` would sweep the uncommitted `status: degraded` markers into the caller's commit, losing the original status); `git_conflict_resolve`, which does not go through `gitWrap`, is the exception.

Unmerged paths in the clone (what `gitx.ErrUnmergedLeft` reports: an autostash re-apply that could not be undone) are no registered conflict, and a sync that failed to fetch never looks for them, so `gitWrap` also refuses a write while `gitx.UnmergedFiles` is non-empty, naming the paths (those the caller can see) and that the operator resolves them in the clone; `SyncOut` ends its retry loop at once on `ErrUnmergedLeft`, like on a conflict, and refuses before any push when the clone holds unmerged paths (the push worker would otherwise meet the same failure at every write).

Reads and `git_conflict_resolve` stay available. `conflicts_list` exposes the
registry and `sync_check` reports `open_conflicts`. `concept_read` with `rev` set to
a conflict's `local_sha` or `remote_sha` reads that side of a page, for a caller who
sees the whole KB; an artifact's remote side has no MCP read.

The async push worker's conflict handler (`OnPushConflict`: it writes `conflicts.json` and the `status: degraded` markers) runs inside the same KB lock as the push that hit the conflict, like the inline push and the read refresh; run after the lock was released, it raced a concurrent write's patch, was swept into that write's commit or erased by its discard.

`git_conflict_resolve(concept_id, strategy, body?)` records one of:

- `ours` — retain the local version;
- `theirs` — retain the remote version;
- `edit` — use the supplied complete reconciled file;
- `union` — both sides' lines, for a reserved `log.md` or `index.md` entry only.

An `edit` body that still has the server's `status: degraded` is committed with
the status the page had: the local version's, else the remote's, else none. When
either committed version is itself `degraded`, the value is the author's and
stays, as does any other status in the body.

When one side deleted the file and the other changed it, the side that deleted it
is chosen like the other one, and choosing it deletes the file, page or artifact;
`conflicts_list` says which side that is, and the answer of the resolution names
what it deleted. An absence is a deletion only when the merge base of the two
sides has the path. A page renamed on one side and edited on both is registered
under the new path, which the other side never had: the strategy of that side is
refused, nothing is recorded, and the other strategy, or `edit` for a page,
resolves it. A file both sides lack and the merge base has is deleted; one that
none of the three has was moved there by git (added in a folder the other side
renamed), and either strategy keeps it. If the final merge no longer has it (a
later local commit moved it on), nothing is left to choose and the merge's own
result stands. A reserved file that conflicted beside a concept and that the
remote deleted keeps its local version: nobody chose its deletion.

A conflict detected again while others are still open keeps its recorded
resolution only while both versions of the page, the local and the remote one,
are those the resolution was made against; a commit on other files drops nothing,
and a file absent from both commits counts as unchanged. A page renamed on one
side is followed under the name the other holds. When a version differs, the file
is in only one of the commits, or a commit cannot be read, the
resolution is dropped and the conflict is pending again: `conflicts_list` shows
`resolution_dropped: true`, and the `git_conflict_resolve` answer that reports
pending conflicts names the page.
`conflicts_list` shows the recorded strategy as `resolution_strategy`, never the
body; the same `concept_id` and `strategy` with no `body` keeps what was
recorded, `edit` included. An uncommitted change of a conflicted file other than
the server's `degraded` marker refuses the merge before anything changes.

Git stops a rebase at the first commit that conflicts, so a sync registers every
file a merge of the two sides would leave conflicted (`git merge-tree`, git 2.38
or newer), each with the same sides, to be resolved in any order. A file that
merge or the final one conflicts on and the registry lacks (an older git) is
registered by `git_conflict_resolve`, which then merges nothing, keeps the
recorded resolutions and says what is open. Where no entry can express it (a
rename or a file/directory conflict) the answer takes the server's markers off
and asks the operator to merge the remote commit in the clone; the next write
drops the entries.

A page may also have stopped conflicting, so every sync that meets the still-open rebase also brings
the entries the rebase did not name to its remote commit. An entry whose remote
page changed, that both sides have and that a merge of the two sides no longer conflicts on leaves the registry: its degraded marker is
removed, a recorded resolution is not applied and is named, and the final merge
brings both sides. None leaves when that merge cannot be computed, or conflicts
on a file no entry covers (a renamed page): the entry takes the new commit
instead. When the entries left all have a resolution, nothing is merged until
the next `git_conflict_resolve`, on any of them or on the page that left;
`conflicts_list` says so. The same comparison of versions is made once
more before the merge, against the newest remote commit the registry records.

After every registered conflict has a resolution, one merge
transaction materializes the selected contents, commits and attempts the push. Only the conflicted pages' degraded markers are stashed and dropped, and the merge commit holds only the resolution: any other uncommitted change in the tree (a hand edit, the residue of a failed write: `commitExternalChanges` is skipped while conflicts are open) stays where it is and `git_conflict_resolve` names it in its answer; if the merge would overwrite it (git refuses the merge: the remote changed, renamed or added something there, `log.md` or an `index.md` included), nothing is merged: the answer names the files edited outside the server, the recorded resolutions stay, and once the operator has committed or removed the edit the same call finishes.
A resolution that ends with a page gone takes its line off the curated index of
its map in the merge commit, as `concept_delete` does, unless the page still
exists (expanded) or that index is untracked or has an uncommitted edit; the answer's findings are computed after it.
The `log.md` entry of the resolution is part of the merge commit and is pushed
with it (not one git ignores and does not track): it is staged on top of the merged `log.md` without touching the file,
so an uncommitted edit of it, tracked or not, stays out of the commit; this
holds only while the edit is not in the way of the merge (the remote did not
change `log.md`), else the merge is refused as above.
On failure it aborts the merge, leaves no entry behind, and keeps the registry
so resolution can be retried.

A conflict exists only while the histories are apart: an entry ends when HEAD
contains its remote commit, after a sync that rebases cleanly or a join made by
hand in the clone, or contains the current `origin/<branch>` (the commit was
force-pushed away). The sync, and `git_conflict_resolve` before it records
anything, remove it with whatever resolution it holds; that resolution is not
applied, and only the `status: degraded` marker leaves the page, also when the
sync moved the page. What git cannot read ends nothing. Until that page conflicts
again the server remembers, in memory only, what ended this way:
`conflicts_list` and `git_conflict_resolve` name it. A sync pulls nothing when
HEAD already contains `origin/<branch>`: a rebase would flatten an unpushed merge
and meet its conflicts again. Before the last resolution is merged the server syncs,
whatever the freshness window says, so the merge is judged against the current
remote; if the sync cannot run, the merge goes through on the last commit seen
and is pushed later.

## Optimistic content concurrency

`concept_read` returns normalized content hashes. Write tools that accept `if_match` reject an update with `stale_write` when the
stored content no longer matches.

There are no session locks, and no write takes or checks a lease. The `lease` tool
([D2891](decisions/D2891-leases.md), [control-plane](control-plane.md)) is advisory: named, expiring claims that
writers who agree to use it respect, which no write tool enforces. Concurrency safety comes from the KB mutex,
content hashes and git conflict handling.

## Search index concurrency

The derived indexes are read and written by concurrent requests — under HTTP a
`search` and a `concept_write` land on different goroutines — and they sit
outside the writer boundary above: the KB mutex serialises the filesystem and
git work, not the in-memory index.

`search.Index` is a pair of plain maps with no synchronization of its own, so
the `liveIndex` wrapper in `internal/mcpserver` owns that discipline. Its read
lock is held for **the whole query**, not just long enough to load the index
pointer: ranking walks the same maps an incremental `add`/`remove` mutates, so
a search that ranks after releasing the lock races every concurrent write, and
the usual symptom is a `concurrent map read and map write` panic rather than a
stale result. The `allow` predicate a caller passes is invoked while that lock
is held and must not call back into the same `liveIndex`.

Incremental updates come from one place: the per-KB `searchReconciler`
(D245). Its mutex serialises reconciliations — a second concurrent `search`
waits, then finds an empty delta — and is taken outside both the KB mutex and
the graph-cache mutex, which `ConceptChanges` takes on its own. `reindex(full:
true)` rebuilds under the same mutex, so a rebuild and a reconciliation never
interleave.

## Graph cache concurrency

The link-graph cache (D241) has its own mutex on the KB, separate from the
writer boundary. It serialises validation — the stat walk and any re-parse —
and the publication of a new view. A view is immutable once published: every
graph reader takes the current one after validating and traverses it without
the lock, so a concurrent write can only make the *next* read see a newer
view. Writes are atomic renames (`writeFileAtomic`: temp file in the same directory, `fsync`, rename, `fsync` of the directory, so a crash cannot leave a renamed but empty file; `WriteConceptBatch` writes the temp files of all its concepts and syncs them together, 8 at a time, then renames them and syncs each directory once, so the order per file holds and a batch costs one overlapped round of syncs, not one per file (#2799); on Windows the rename retries with backoff while a reader holds the destination open without `FILE_SHARE_DELETE`, and the directory sync is a no-op; a reader whose open meets that rename gets a sharing violation, so `ReadRaw` retries it briefly, up to 6 attempts in about 63 ms). A temp file orphaned by a kill is junk (`.tmp-wiki-*` in `JunkPatterns`, so never committed) and Meridian's start-up (`SweepStaleTempFiles`, not every `Open`) removes the regular, untracked ones named exactly as `os.CreateTemp` names them that are older than the lock timeout, when it can take the KB lock without waiting. So a validation reads either the old file or
the new one, never a torn one. The maps a view exposes (`Links`,
`IncomingLinks`) are shared across readers and must never be mutated.

Resolving a cross-KB link (`CrossTarget`, `CrossIncoming`, `CrossInboundDigest`)
reads the *other* KB's graph snapshot under its graph cache mutex only, never its
git lock: that mutex is a leaf (no code holding it takes a git lock, and this
KB's view is released before another's is read), so a lint or a write of KB A
under A's git lock cannot deadlock with a transfer holding both locks. It never
writes to the other KB. `CrossLinkedFrom` (which mounted KBs link to this one, the input of the revision suffix) reads one snapshot at a time under each KB's leaf mutex, never two together. The price: it sees the other KB's working tree as served,
which can be a few milliseconds ahead of its commit; the next read corrects it.

## Plugin tool calls

A plugin tool (a pinned plugin's `server.star`) takes its plugin's slot, then one of four process-wide slots, both
within the pin's `call_timeout` (which starts at the request), else the call fails `busy` and gives back what it took:
two top-level calls of one plugin never run together, calls of different plugins do, at most four at once
([D2889](decisions/D2889-plugin-slots.md)). A call whose request ends (the page cancelled it, the client left) gives its
slots back at once, and one still waiting for a slot fails `cancelled`, not `busy`. The heap watchdog samples the whole process, so a script running
beside another counts the other's allocations against its cap. The slots serialise scripts only: the
core tools of other callers run beside a script, and their allocations count against its heap cap too, so a script that
allocates little can be cancelled by a busy server (the cap is approximate by design, `starcore/limits.go`). The tool takes no KB lock itself: it is not git-wrapped,
and each `kb.call` it makes is an ordinary call that takes the lock, runs the write veto and writes its own audit pair
inside the plugin call's pair. A call that holds a slot never waits on one again: an export it calls, of its own plugin or of a dependency, runs
inside the caller's slot, so a dependency's export can run beside a top-level call of that dependency. `kb.call`
refuses a plugin tool.

## Operator recovery

Cartographer does not promise automatic repair of arbitrary interrupted git
state. Before mounting a KB, the checkout should have no active merge/rebase
and no unexplained working-tree changes. Back up the repository and follow the
[deployment recovery procedure](deployment.md#backup-and-disaster-recovery)
for storage or remote failures.

A clone left with an open rebase by a server that wrote no marker is not undone by itself: run
`git -C <clone> rebase --abort`, then `git -C <clone> fsck`. The commits are pushed by the next write.
A rebase left open by a server older than 0.34, which recorded no flag for a start to prove it the
server's, and one found at start in a KB that is a folder of a larger repository, which a start does not
look into, are left for the operator as well.
