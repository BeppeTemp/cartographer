# Deprecation and support policy

Which surfaces of Cartographer are promised, how much notice a removal gets and which versions
receive fixes. The other pages point here: [api](api.md) §What each tier promises for the HTTP
tiers, [deployment](deployment.md) §Upgrades, schema migration, and repo growth for the notes of each
release. Why: [D2601](decisions/D2601-deprecation-and-support-policy.md).
The policy applies from the release that ships this page, and to nothing before it.

## The contracts

The list is closed. A contract is one of:

- the stable `/api/v1` routes ([api](api.md)): a stable route is never removed within `/api/v1`; a break is a new prefix (`/api/v2`) served beside the old one, and the old prefix is then retired under the notice rule below;
- the MCP tools documented in [control-plane](control-plane.md): their names, arguments and the documented response fields;
- the configuration keys: the server YAML and environment ([deployment](deployment.md)), a KB's `settings.yaml` and `.cartographer.yaml`;
- the CLI commands and flags documented in [configurator](configurator.md);
- the KB on-disk format documented in [data-plane](data-plane.md);
- the plugin manifest and the hook contract ([plugins](plugins.md), [hooks](hooks.md)); the protocol versions of hooks follow [hooks](hooks.md) §Transport and versioning (a breaking change is a new version, and the server supports its own and the one before).

Everything else is not a contract and may change in any minor release: preview routes, `/api/ui/v1`,
the Atlas internals, the wording of messages and findings, and output texts. Before 1.0 such a change
may also break compatibility (`CONTRIBUTING.md`, pre-1.0 note).

## Notice before a removal

A contract is marked **deprecated** in minor N and removed no earlier than minor N+1. A removal in the
same release that announces it is not allowed for a contract on the list. A change that keeps the old
form working beside the new one is not a removal.

## Supported versions

Only the latest minor receives fixes, security fixes included (`SECURITY.md` §Supported versions).
The previous minor, N-1, stays upgrade-compatible: an install on N-1 upgrades to N with no manual
step beyond the documented ones: every change that is not additive, a deprecation or not, records
its step in the upgrade notes of the release, the `0.<minor>:` bullets of [deployment](deployment.md) §Upgrades, schema migration, and repo growth. An upgrade that skips a minor is not covered: go through each one.

## How a deprecation is announced

In the release that deprecates it, the same change carries all of these:

- the page that defines the contract says it is deprecated and names the replacement;
- the changelog entry: release-please has no deprecated section, so the deprecation is announced in the commit title of the change, which says "deprecate" and names the minor that removes it;
- the upgrade notes of [deployment](deployment.md) §Upgrades, schema migration, and repo growth, with the minor that removes it.

There is no `deprecated` marker yet in the OpenAPI document (`internal/openapi`) or in the tool
descriptions. The first deprecation of a route or a tool adds it, with the generator support, in the same change.
