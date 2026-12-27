---
topic: client-configurator
amends: D1723, D1753
---

# D-new-plugin-path-spellings — A plugin's path is compared the way the file system reads it

**Decision.** A segment a plugin chose is compared with a denied or protected name with full case folding for the characters that spell ASCII letters (`configurator.SameSegment`, `FoldSegment`), on every OS:

1. A closed table of 11 characters, standard library only.
2. Nine of them (U+017F, U+212A, U+FB00 to U+FB06) are refused wherever a plugin names or meets them: a grant, a provider path, a script's path or pattern, a file a glob visits.
3. `ß` and `ẞ` are accepted and compared as `ss`.
4. Compatibility normalisation is not applied.
5. The file calls have a second check, identity: what exists on the way to the file is compared with the denied places by `os.SameFile`. A provider path is fixed text of an approved file and gets the table alone.
6. The file system is not asked instead of the table.

**Why.** APFS applies full case folding, so one character can stand for two or three plain letters, and a lower-case comparison misses it. Measured on APFS over every code point: exactly 11 characters are read as plain ASCII letters beyond upper and lower case (`ß` and `ẞ` as `ss`, U+017F as `s`, U+212A as `k`, U+FB00 to U+FB06 as `ff`, `fi`, `fl`, `ffi`, `ffl`, `st`, `st`), and no character is ignored. Every denied name is ASCII, so only these can spell one. Nobody needs the nine in a path, and the person who approves cannot tell them from plain letters; `ß` is an ordinary letter of German and refusing it would close folders such as `Straßen`. 1661 other characters become ASCII under compatibility normalisation, but APFS keeps them apart (full-width letters, `º`, `…`, U+202F, which macOS puts in the names of screenshots). Composed and decomposed accents are one file and never spell an ASCII name; Greek `ς` and `µ` fold, but never to ASCII. Identity refuses a spelling the table does not know, and a hard link to a denied file.

**Alternatives rejected.**
- `golang.org/x/text` folding: moves an indirect dependency to the direct block for a table that does not change (Unicode keeps the folding of an assigned character).
- Compatibility normalisation: APFS does not use it to find a file, and it would refuse macOS's own screenshots.
- Asking the file system alone: a denied place that does not exist yet has no identity, and a write would create it.

**Consequences.** A new comparison of a plugin's path or name with a list uses these functions. An installed plugin with one of the nine characters in a grant or provider path becomes invalid. On Linux the comparisons that keep the case still spell the 11 out. Identity covers a denied place, every entry of home denied by its name (the client's config and token files, `.gitconfig`) and the files directly in a denied folder, not files deeper in it (a store such as `.cargo` holds more files than a call can look at). The denied places are looked up once per call; a glob checks only its literal segments, not the names a folder lists, so it may list a hard link that a read then refuses.
