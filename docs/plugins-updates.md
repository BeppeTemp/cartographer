# Plugins: newer versions at the source

How a client learns that an installed plugin ([plugins](plugins.md)) has something newer where it came from. The check
only informs: nothing is fetched, stored or approved.

## What is compared

`update_available` compares two trees of this machine, the installed one and the approved one. Whether the **source** has
something newer is asked with `git ls-remote`, which fetches no content and never prompts.

| The plugin is at | It is behind when | Command |
|---|---|---|
| a version tag | a higher stable version tag exists | `plugin install <source>@<tag>` |
| a branch, or no ref | the branch, or the remote's HEAD, is at another commit | `plugin update <name>` |
| a commit, a folder, or it is disabled | never asked | |

A tag counts only as a plain `X.Y.Z` in the form of the pinned one (with the `v` or without). No other name, and no error
text, from the remote is printed. A credential in the source URL is left out of the command, which says so
(`newer_command_incomplete`).

## When the source is asked

- The session-start `update notice` asks a source once a day, and again only the day after a failed attempt too. All
  the sources share one deadline of 3 s. The notice names at most three plugins.
- `update check` asks now.
- `status`, `agents`, `plugin list` and `doctor` read only the cache (`plugin-check.json` beside `update-check.json`),
  print `newer at the source: <version>` and keep their exit code. An answer is dropped when the plugin's source or ref
  changes. `doctor` reports a silent source (`plugin-source`) after a day of failures.

`update_check: false` and `CARTOGRAPHER_NO_UPDATE_CHECK=1` turn it off with the release check. Why:
`D3013`.
