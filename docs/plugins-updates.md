# Plugins: newer versions at the source

How a client learns that an installed plugin ([plugins](plugins.md)) has something newer where it came from. The check
only informs: nothing is fetched, stored or approved.

## What is compared

`update_available` compares two trees of this machine, the installed one and the approved one. Whether the **source** has
something newer is asked with `git ls-remote`, which fetches no content and never prompts:
it starts no askpass program either, so a private source needs a credential helper or an ssh remote.

| The plugin is at | It is behind when | Command |
|---|---|---|
| a version tag | a higher stable version tag exists | `plugin install <source>@<tag>` |
| a branch, or no ref | the branch, or the remote's HEAD, is at another commit | `plugin update <name>` |
| a commit, a folder, or it is disabled | never asked | |

A branch also moves with a commit that changes only what a plugin leaves out (`README*`, `LICENSE*`, `CHANGELOG*`,
`docs/`, `.git*`): `plugin update` then records the commit, answers `up to date` and asks for no approval.

A tag counts only as a plain `X.Y.Z` in the form of the pinned one (with the `v` or without). No other name, and no error
text, from the remote is printed. A credential in the source URL is left out of the command, which says so
(`newer_command_incomplete`).

## When the source is asked

- The session-start `update notice` asks a source once a day, and again only the day after a failed attempt too. All
  the sources share one deadline of 3 s. The notice names at most three plugins.
- `update check` asks now.
- `status`, `agents`, `plugin list` and `doctor` read only the cache (`plugin-check.json` beside `update-check.json`),
  print `newer at the source: <version>` and keep their exit code. An answer is dropped when the plugin's source, ref or
  installed commit changes: until the source is asked again nothing is reported as newer. `doctor` reports a silent source (`plugin-source`) after a day of failures.

## In the Atlas

The client settings report, sent at `sync`, reads the cache and asks no source. For each plugin it adds `newer_version`
(a tag) or `newer_commit`, and `source_checked_at`, the time of the answer. All three are absent, which the Atlas shows
as `unknown`, for a plugin never asked, a source whose last attempt failed, an answer with nothing to compare, a check
turned off and an older client. Settings → Plugins shows them per machine ([plugins](plugins.md)).

`update_check: false` and `CARTOGRAPHER_NO_UPDATE_CHECK=1` turn it off with the release check. Why:
`D3013`.
