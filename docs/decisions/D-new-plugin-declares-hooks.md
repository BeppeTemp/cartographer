---
topic: control-plane
---

# D-new-plugin-declares-hooks — A plugin's manifest lists the hook points it implements

**Decision.** A schema 2 manifest lists them in `components.server.hooks`, judged against `hooks.Points()`, the one
list the config check also uses. A configured point the list lacks stops the start. A plugin without the key starts
with one warning per hook; **the release after the one that ships this turns the warning into an error**. A
declaration grants nothing: the operator's `hooks:` entry stays the only act that activates a hook.

**Why.** A wrong plugin and point pair started and failed on the first call. A list the author wrote makes such a pair
certainly wrong, so it is refused at once; existing plugins have no list, so an immediate error would break a working
start. An older server learns of the key from the plugin's `cartographer` floor, as with `server_depends` (D2700).

**Alternatives rejected.**
- A second list in the manifest parser, kept equal by a test: two sources. `core` imports `hooks`, a leaf.
- An sdk family `hooks`: a family owns a folder, and this has none.
- An error at once for a plugin without the key: breaks working servers.
- A warning for a point the list lacks: the author said what the plugin implements.
- A validator rule refusing the key under a lower floor: no earlier key has one.

**Consequences.** A new hook point goes into `hooks.Points()`. The release after deletes the warning branch of
`buildServerHooks`, makes a missing list the same error as a missing point, and updates `docs/hooks.md` and
`TestBuildServerHooksDeclaredPoints`.
