---
topic: data-plane
---

# D2790 — Every writer of asset bytes checks the signature of a fixed set of extensions

**Decision.** `WriteAsset` (so `asset_write`) and the preflight of `concept_transfer`, the two writers of asset bytes, refuse a file whose leading bytes do not match its extension, for png, jpg/jpeg, gif, webp, avif, pdf, the zip family (zip, docx, xlsx, pptx; an encrypted Office file is OLE2) and svg; every other extension takes any bytes. A refusal is the whole quarantine: the file is not stored, there is no state and no folder. Lint reports what git brought as `asset_signature`, with bounded reads. An SVG is judged by shape (one `svg` root element, DTD and entities tolerated) and served as D2078 says.

**Why.** A `.png` that was a script or an `.svg` that was an HTML page was stored, versioned and, for an image extension, served by the Atlas. Assets also reach a KB through git, where no tool runs, so the write path alone is not enough and lint covers the rest. `concept_transfer` copies assets verbatim without `WriteAsset`, so it needed its own call or an asset that reached one KB through git would be written into another unchecked. The check costs a refusal for an agent that wrote placeholder bytes under a checked extension.

**Non-goals.** This is a mislabel check on the leading bytes, not a malware or content scan: a polyglot passes (a PNG followed by a ZIP tail); `%PDF-` is accepted anywhere in the first 1024 bytes, as PDF readers do; a zip is judged by signature only (nothing is decompressed, no OOXML inner check); script in an SVG is not judged (D2078's CSP makes it inert). No other write path writes assets today (`concept_batch`, the dry-run preview and the import session do not); a path added later must call `CheckAssetSignature`.

**Alternatives rejected.**
- A quarantine state: a new data model and an Atlas surface for a file nobody wants.
- Scanning SVG scripts: D2078's CSP already neutralises them, and a scan is a content judgement this check does not make.
- An inner OOXML check: a decompression the check does not need to catch a mislabel.
- `x/text` charset tables for the SVG: an unknown declared charset is read as Latin-1 for structure, which never refuses.
- Putting the transfer check in `collectTransferFilesBounded`: `artifact_move` shares it and artifacts are not assets, so it runs in `concept_transfer` after the collection.

**Consequences.** A new writer of asset bytes calls `CheckAssetSignature` (a comment on `WriteAsset` and on the transfer preflight says so). Fixtures that write fake bytes under a checked extension through a writer use real header bytes. The SVG walk bounds element nesting at 1024 levels, so a deeper drawing is refused as `text`.
