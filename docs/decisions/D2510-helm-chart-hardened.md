---
topic: deployment-release
---

# D2510 — The chart runs Meridian on a read-only root and offers digests and a NetworkPolicy

**Decision.** Meridian's container runs with `readOnlyRootFilesystem: true` and an `emptyDir` on `/tmp`, by default and with no value to switch it off but overriding `meridian.securityContext`, as the Surveyors already did. `meridian.image.digest` and `surveyorImage.digest` pull `<repository>@<digest>` and ignore the tag; a Surveyor entry with its own repository or tag does not inherit the default digest. `networkPolicy.enabled` (default `false`) renders an ingress policy that opens Meridian's port to the release's Surveyors and to `networkPolicy.ingressFrom`, and one that closes the Surveyor pods.

**Why.** Operators who deploy into a hardened cluster added the three by hand; a release run on a read-only root (`--read-only --tmpfs /tmp`, with sops, `secret_set`, the audit log, `/api/v1` and the Atlas exercised) wrote nothing outside `/data` and `/tmp`, so the default costs nothing that works today. The NetworkPolicy stays opt-in because a cluster whose plugin does not enforce it would give a false sense of isolation, and one that does would cut off clients the chart cannot name.

**Alternatives rejected.** A `readOnlyRootFilesystem` value: a second way to say what `securityContext` already says. A default egress policy: git remotes, hook and model endpoints differ per install, and a wrong one breaks the clone at start. Digest instead of tag: the release notes and the attestations name tags, and a digest-only chart could not be installed from its own `appVersion`.

**Consequences.** A new path Meridian writes outside `/data` must go under the temp directory or the data volume, or the chart breaks it; `test/helm/run.sh` pins the read-only root and the `/tmp` mount, and the image smoke is where a write outside them would show. A digest set with a moved tag keeps the old image: the digest wins.
