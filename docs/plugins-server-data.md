# Plugins: the server side's data

A server side contributes data besides its optional script: roles, presets and personal-data patterns. This page is the
reference for those families; the manifest, the store, the approval and the pin keys are in [plugins](plugins.md), the
script in [plugins-server-scripts](plugins-server-scripts.md). The hook points a server side implements are its
`hooks` key, described in [plugins](plugins.md) §Schema 2: sides and sdk levels.

## Roles, presets and personal-data patterns

A server plugin contributes data and, with the scripts family, one script ([plugins-server-scripts](plugins-server-scripts.md)), only what a pinned digest approved. Three data families, because a KB's
behaviour is carried by the KB and must not differ per server (D746, D906):

- **Roles** are used by Meridian's own authorization. A role of a plugin is a template: the operator's `auth.roles`
  entry takes it with `from: <plugin>/<role>` and `kbs: [...]` (the KBs it applies to) instead of `rules`; at start
  `config.ExpandPluginRoles` writes one copy of each rule per KB, and the same `ValidateAuthRoles` that judges a role
  the operator wrote judges the result. Tokens name the operator's role, never the plugin's, and a token gets the role
  only if the operator's config names it: a plugin cannot widen a principal, cannot shadow a role of the operator's
  (a duplicate name is refused) and cannot deny (the grammar has no deny rule). An unknown plugin, an unpinned one or
  a plugin without that role is a start error, as is a plugin whose role fails the rule grammar. The preview lists
  each role with its rule count and widest access, and says when `artifacts: rw` is reachable. A reload of the auth
  section re-applies the plugins loaded at start.
- **Presets** are handed to an authorised writer by `preset_list` (advanced, read-only: `docs/control-plane.md`),
  who applies them with `artifact_write` for each template and `map_create`, under the caller's own scopes. The tool
  returns no KB data and the same result for every principal. A preset's contract may carry `map_description` (one line, at
  most 140 characters), which the writer passes to `map_create` as `description`; the preset's own `description` describes
  the preset. A preset's dashboards (`presets/<name>/dashboards/<name>.yaml`,
  judged by shape only: a field or id a widget names is not checked, the KB does not exist yet) come back as ready `ops`:
  the writer sends them as they are to `dashboard_patch {name, if_match: "", ops}`, which creates the dashboard and refuses an
  existing name (applying a preset never overwrites a dashboard the owner edited). The KB then keeps the dashboard as an
  ordinary versioned file; nothing is served live from the plugin. A preset made of dashboards only has no map to create.

- **Personal-data patterns** (`personal_data/<name>.yaml`) add kinds to the `personal_data` lint check, the one that looks for an
  email address, an IBAN or an Italian fiscal code (`docs/lint.md`). A match is a finding of the same check with the kind
  `<plugin>/<kind>`, located and counted like a built-in one, and it never carries the matched text. It obeys each KB's
  `personal_data` setting (`warn`, `block`, `off`). The pattern is data, not code: Go's regexp is RE2, which runs in time linear
  in the text whatever the pattern, and the loader bounds the rest (300 characters, 32 per plugin, no named group, never the
  empty string). A pin is the server's: the patterns apply to every KB the server mounts, are installed once at start (a changed
  pin takes a restart), and are **not** applied by a lint run from the command line without the server's config.

The start log says `roles N, presets M` per plugin (`, personal data K` when it has any). The preview of a server side (`plugin vendor` prints it) lists them, and the dashboards each preset carries.
