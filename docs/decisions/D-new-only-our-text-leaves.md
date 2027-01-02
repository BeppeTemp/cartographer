---
topic: client-configurator
amends: D126
---

# D-new-only-our-text-leaves — a removal takes only what Cartographer wrote: foreign tables move out, a marker inside a string is text, a file that was there and empty stays

**Decision.** D126 settled the block *rewrites*; this settles the three shapes the same rule takes
on the removal side and on the empty file, for `config.toml`, the instructions files and the hook
files. Amends D126.

- **A removal relocates too.** Before a block is cut, every top-level table inside the span that
  the block's servers do not own moves out, verbatim, to just before the begin marker, with the keys
  below the block that belong to it (`configurator.RemoveCodexBlock`, the removal of an old hook
  block, the lone-marker repair). The tables of the servers the block holds — approvals included —
  go with it, and a loose key of another server is left where it is.
- **A marker inside a string is text.** `configurator.WhereCodexMarkers` answers *outside*, *inside*
  or *both* for a pair of marker lines, on the lines `codexLines` marks as inside a multi-line
  string, and runs before `blocktext` looks for the block: every line quoted means the file holds no
  block, so the removal leaves it byte-identical and succeeds; one quoted beside one outside means
  nothing says where the block ends, so the removal is refused with a reason naming the file and
  nothing is written. The write path keeps refusing both shapes, as D100039 says.
- **A file that was there and empty stays.** A file that existed and held nothing — white space
  only, or `{}` for a `hooks.json` — when Cartographer first wrote in it is on the created-files
  ledger's `empty` list, and a removal that would leave it empty keeps it empty instead of deleting
  it. The record ends with the write that kept the file, or with the file's deletion; the ledger
  goes with its last entry, as before.

**Why.** D126's own reasoning — Cartographer owns only the text it wrote — was applied to the write
path only, so the mirror cases lost data: `registerMCPServerOwned` wrote a KB's server without the
eviction, `RemoveCodexBlock` cut the whole span, and a marker line inside a `"""` value counted as a
marker, so a removal deleted text a client had written between our two lines. The empty file is the
same rule read differently: a blank `CLAUDE.md` the person had is theirs, and our block leaving it
does not make it ours to delete. The cost: a removal now moves more text than it cuts, so a file
whose foreign tables sit inside our span changes shape on every removal that touches it; and a file
that was there and empty stays on disk after a disconnect, where before it went.

**Alternatives rejected.**

- Parse `config.toml` and write back only the keys we own: D58 forbids it, and a re-serialize drops
  every comment and reorders the file, which is the damage the eviction exists to avoid.
- Refuse a removal whenever a foreign table is inside the span, as the write path refuses a quoted
  marker: the person would have to clean up by hand before every `disconnect`, for tables Codex
  itself put there; moving them out is the answer D126 already gives for the rewrite.
- Count a quoted marker as a corrupted block and repair it (`RepairCodexLoneMarker`): the repair
  would delete the client's string, which is exactly the loss; a single quoted line is now left
  alone and a mixed pair is refused.
- Guess from the file's mtime, or from a hash of its empty content, whether the blank was the
  person's: nothing on disk tells the two cases apart, so the ledger records it at the first write
  and a client connected before this version has no record and its file is still deleted.
- Keep every file a removal empties, created ones included: D63 and D1269 say a file Cartographer
  created goes with its last content, and keeping them would leave the residue the round-trip tests
  exist to prevent.

**Consequences.** `internal/blocktext` stays unaware of the ledger: `RemoveAfterKeepEmpty` takes the
instruction from the caller, and the caller reads it from the ledger. Every removal path that cuts a
managed block calls `WhereCodexMarkers` first, so a new one has to as well. The ledger's `empty` list
follows the same validation as `dirs` (`readCreated` drops what `validLedgerDir` refuses), and
`NoteEmpty` takes both `created` and `blank`, because a write that makes the file drops a stale
record. D126 holds and is widened: its eviction now runs on the removal side too, and a table moved
out and then taken back as the server's own by the write that follows is reported once, by the
adoption's message. What the files look like after a disconnect is in the topic pages
(`docs/configurator.md` §Format of the generated files, §`cartographer disconnect`,
`docs/sync.md` §Pruning), not here.