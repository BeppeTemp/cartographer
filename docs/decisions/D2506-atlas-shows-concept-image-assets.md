---
topic: architecture
---

# D2506 — The Atlas shows the image assets a concept embeds

**Decision.** A Markdown image in a concept body whose source is a relative path naming an image asset of that same
concept (D106) is shown in the Atlas. Meridian serves the bytes at the internal-tier route
`GET /api/ui/v1/kbs/{kb}/asset?id=&path=`, for the image types on an explicit list (AVIF, GIF, JPEG, PNG, SVG, WebP) and
for a concept the caller sees; the Atlas reads it with the bearer token and shows it as a `data:` URL, as it does the
branding logos (D2078). Every other image, remote or not an asset, stays the placeholder it was.

**Why.** An expanded concept already owns its evidence as assets, and the documented way to cite one is a relative link
from the body; a diagram or a screenshot cited that way rendered as a placeholder, so a reader of the Atlas had to fetch
the file with `asset_read` to see what the page was about. The promise behind the placeholder is that the Atlas makes no
off-origin request from KB content; an asset is read from Meridian itself, under the caller's own visibility, so the
promise holds.

**Alternatives rejected.** Serving every asset type: the read-only Atlas would become a file server for a concept's
scripts and inventories, which `asset_read` already covers for an agent. A plain `<img src>` pointing at the route: it
cannot carry a token held in memory, and the page's CSP allows `img-src data:`, not another source. Putting the route in
the public API tiers: the only reader is the Atlas; it can be promoted when an external client needs it.

**Consequences.** Every refusal (hidden concept, missing file, path leaving the owner, type off the list, concept not
expanded) is the same `404`, so the route reveals nothing a caller could not read with `asset_read`. An SVG is served
with `nosniff` and a CSP with `default-src 'none'` and `sandbox`, and is shown only through an `<img>`, where its scripts
never run. The bytes carry `Cache-Control: private, no-cache` with the sha256 as `ETag` (`304` on a match), one more
exception to the `no-store` of the other UI routes (D2077), so the Atlas revalidates an image instead of reading it again.
A read is audited like `asset_read`, with the concept id and the asset path: `path` joins the query parameters the API
audit records (D2512). The static demo exports no asset: there the image stays a placeholder.
