package config

import (
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/settingschema"
)

// Schema is the key table of the server config.yaml (D747): every YAML key
// Load accepts, with what it does, its values and default, and the environment
// variable and flag that override it. The comments written into the file, the
// generated config.example.yaml and the config view all read it. The Env and
// Flag columns are also compared with the table in docs/deployment.md
// (envdocs_test.go).
//
// It is a table and not struct tags because the server config is a raw/public
// struct pair with env and flag layers on top. TestSchemaMatchesStructs fails
// when a key is added to rawConfig or KBSpec without an entry here, or an entry
// outlives its key: a new setting starts in this table.
//
// Scope kb marks the kbs[] keys that describe how a KB is run rather than the
// machine that runs it; the others are bound to one server. A KB carries the kb
// keys itself in its settings.yaml (D746) and that file wins over kbs[].
var Schema = settingschema.Schema{Keys: []settingschema.Key{
	{Path: "http", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Env: "CARTOGRAPHER_HTTP", Flag: "--http", Restart: true, Example: `":39273"`,
		Description: "Listen address of the HTTP transport, for example :39273. Empty serves MCP over stdio."},
	{Path: "data", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Env: "CARTOGRAPHER_DATA", Flag: "--data", Restart: true, Example: "/data",
		Description: "Directory whose direct subdirectories are discovered as KBs, and where remote KBs are cloned. The name credentials is the server's own and is never discovered.",
		Previous: []string{
			"Directory whose direct subdirectories are discovered as KBs, and where remote KBs are cloned.",
		}},
	{Path: "credentials_dir", Scope: settingschema.ScopeServer, Type: "string", Default: "<data>/credentials", Env: "CARTOGRAPHER_CREDENTIALS_DIR", Restart: true, Example: "/etc/cartographer/credentials",
		Description: "Directory with every secret file, looked up by KB name: <kb>.ssh, <kb>.token and <kb>.age (each with a default.* for the KBs without their own), <kb>.signing (the artifact signing seed, no default) and known_hosts (one file for every remote). On Kubernetes it is one mounted Secret (defaultMode 0440 with the pod's fsGroup). A file readable by other users, or by the group when it is the server's own, is warned about once at start."},
	{Path: "update_check", Scope: settingschema.ScopeServer, Type: "bool", Default: "true", Env: "CARTOGRAPHER_UPDATE_CHECK", Flag: "--update-check", Restart: true,
		Description: "Look up the latest release once a day and report it in /health and kb_status when it is newer; the Atlas reads the release history from the same GitHub list when someone opens it. Off, the server makes neither call. A dev build never checks.",
		Previous: []string{
			"Look up the latest release once a day and report it in /health and kb_status when it is newer. A dev build never checks.",
		}},

	{Path: "maintenance.auto_repair", Scope: settingschema.ScopeServer, Type: "bool", Default: "true", Env: "CARTOGRAPHER_MAINTENANCE_AUTO_REPAIR", Restart: true, Example: "true",
		Description: "Run the safe repairs of every KB in the background, once a day and after a pull that changed it. false stops that timer only: repair on write, the write gate and kb_repair are not affected. While a live Surveyor declaring the repair task keeps repairing a KB, the timer skips that KB."},
	{Path: "auth.mode", Scope: settingschema.ScopeServer, Type: "string", Values: "on | off | auto", Default: "auto", Env: "CARTOGRAPHER_AUTH", Restart: true, Example: "auto",
		Description: "Bearer-token authentication of the HTTP transport. auto turns it on when at least one token is configured."},
	{Path: "auth.tokens", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Env: "CARTOGRAPHER_TOKENS", Flag: "--tokens", Secret: true,
		Example:     "- token: ${CARTOGRAPHER_TOKEN_CI}\n  id: ci\n  scopes: [kb:kb-a:rw]\n- ${CARTOGRAPHER_TOKEN_ADMIN}",
		Description: "Bearer tokens: a bare string (admin, every KB) or a mapping with token, scopes (kb:<name>:r or kb:<name>:rw), roles, id, kind (human, client or surveyor) expires_at (RFC 3339; required for client and surveyor, which are never admin) proxy (true for the bearer of the SSO proxy of auth.proxy_identity) and plugin (the name of a plugin pinned in plugins: the token is that plugin's service identity, plugin:<name>/<id>, kind client, never secrets and no artifact writes unless a role rule says artifacts: rw). A token may be written ${NAME} to read it from the environment, or given as token_file: an absolute path whose content is the token (needs an id, exclusive with token, at most 4096 bytes, no inner whitespace; a missing or invalid file stops the start; YAML only, the environment and flag forms cannot carry it). A running server picks up a changed list without a restart, at the next poll of the file or on SIGHUP (auth.reload_interval).",
		Previous: []string{
			"Bearer tokens: a bare string (admin, every KB) or a mapping with token, scopes (kb:<name>:r or kb:<name>:rw), roles, id, kind (human, client or surveyor) expires_at (RFC 3339; required for client and surveyor, which are never admin) proxy (true for the bearer of the SSO proxy of auth.proxy_identity) and plugin (the name of a plugin pinned in plugins: the token is that plugin's service identity, plugin:<name>/<id>, kind client, never secrets and no artifact writes unless a role rule says artifacts: rw). A token may be written ${NAME} to read it from the environment. A running server picks up a changed list without a restart, at the next poll of the file or on SIGHUP (auth.reload_interval).",
			"Bearer tokens: a bare string (admin, every KB) or a mapping with token, scopes (kb:<name>:r or kb:<name>:rw), roles, id, kind (human, client or surveyor) expires_at (RFC 3339; required for client and surveyor, which are never admin) and proxy (true for the bearer of the SSO proxy of auth.proxy_identity). A token may be written ${NAME} to read it from the environment. A running server picks up a changed list without a restart, at the next poll of the file or on SIGHUP (auth.reload_interval).",
			"Bearer tokens: a bare string (admin, every KB) or a mapping with token, scopes (kb:<name>:r or kb:<name>:rw), roles, id, kind (human, client or surveyor) and expires_at (RFC 3339; required for client and surveyor, which are never admin). A token may be written ${NAME} to read it from the environment. A running server picks up a changed list without a restart, at the next poll of the file or on SIGHUP (auth.reload_interval).",
			"Bearer tokens: a bare string (admin, every KB) or a mapping with token, scopes (kb:<name>:r or kb:<name>:rw), roles, id, kind (human, client or surveyor) and expires_at (RFC 3339; required for client and surveyor, which are never admin). A token may be written ${NAME} to read it from the environment.",
			"Bearer tokens: a bare string (admin, every KB) or a mapping with token, scopes (kb:<name>:r or kb:<name>:rw), roles and id. A token may be written ${NAME} to read it from the environment.",
			"Bearer tokens: a bare string (admin, every KB) or a mapping with token, scopes (kb:<name>:r or kb:<name>:rw), roles, id, author_name and author_email. A token may be written ${NAME} to read it from the environment.",
		}},
	{Path: "auth.roles", Scope: settingschema.ScopeServer, Type: "list", Default: "[]",
		Example:     "- name: runbook-editor\n  rules:\n    - kb: kb-a\n      access: rw\n      maps: [infra]\n      types: [Runbook]",
		Description: "Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes, secrets: none to refuse the secret tools (they stay in tools/list, a call answers secrets_restricted), the concept fields that point at a secret and the KB's secret files in the Atlas, or secrets: allow to keep them; an omitted key keeps them for a human token and means none for a kind: client token (secrets: allow needs a server of 0.33 or later: remove it before a rollback to 0.32, which refuses it), and writes: drafts to limit the rule's write to pages whose status is draft). A role may take its rules from a role of a pinned plugin instead (from: <plugin>/<role>, kbs: the KBs they apply to, one copy of each rule per KB); the plugin supplies the template and only the roles you name here, on the tokens you give them, apply. A running server picks up a change without a restart.",
		Previous: []string{
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes, secrets: none to refuse the secret tools (they stay in tools/list, a call answers secrets_restricted), the concept fields that point at a secret and the KB's secret files in the Atlas, or secrets: allow to keep them as an omitted key does (write it only once every replica runs 0.33, and remove it before a rollback to 0.32, which refuses it), and writes: drafts to limit the rule's write to pages whose status is draft). A role may take its rules from a role of a pinned plugin instead (from: <plugin>/<role>, kbs: the KBs they apply to, one copy of each rule per KB); the plugin supplies the template and only the roles you name here, on the tokens you give them, apply. A running server picks up a change without a restart.",
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes, secrets: none to withhold the secret tools, the concept fields that point at a secret and the KB's secret files in the Atlas, or secrets: allow to keep them as an omitted key does (write it only once every replica runs 0.33, and remove it before a rollback to 0.32, which refuses it), and writes: drafts to limit the rule's write to pages whose status is draft). A role may take its rules from a role of a pinned plugin instead (from: <plugin>/<role>, kbs: the KBs they apply to, one copy of each rule per KB); the plugin supplies the template and only the roles you name here, on the tokens you give them, apply. A running server picks up a change without a restart.",
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes, secrets: none to withhold the secret tools and the concept fields that point at a secret, and writes: drafts to limit the rule's write to pages whose status is draft). A role may take its rules from a role of a pinned plugin instead (from: <plugin>/<role>, kbs: the KBs they apply to, one copy of each rule per KB); the plugin supplies the template and only the roles you name here, on the tokens you give them, apply. A running server picks up a change without a restart.",
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes, and secrets: none to withhold the secret tools and the concept fields that point at a secret). A role may take its rules from a role of a pinned plugin instead (from: <plugin>/<role>, kbs: the KBs they apply to, one copy of each rule per KB); the plugin supplies the template and only the roles you name here, on the tokens you give them, apply. A running server picks up a change without a restart.",
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes, and secrets: none to withhold the secret tools and the concept fields that point at a secret). A running server picks up a change without a restart.",
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, and artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes). A running server picks up a change without a restart.",
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types, and artifacts: r to withhold the skill, agent and hook write tools from a rule that otherwise writes).",
			"Named permission sets that tokens reference by name; each has a name and rules (kb, access r or rw, and optional maps, journals, types).",
		}},
	{Path: "auth.proxy_identity", Scope: settingschema.ScopeServer, Type: "map", Default: "{}", Restart: false,
		Example:     "trusted_addresses: [192.0.2.10/32]\nuser_header: X-Forwarded-User\ngroups_header: X-Forwarded-Groups\ngroup_roles:\n  staff: [runbook-editor]",
		Description: "Per-user identity behind an SSO proxy. The proxy authenticates with a token declared proxy: true (never admin; its scopes or roles are the ceiling of every person behind it) and names the person in a header; the server believes the header only from trusted_addresses and on that token. The groups map to roles through group_roles; group_grants and a grants hook can grant more, under the same ceiling. A running server picks up a change without a restart.",
		Previous: []string{
			"Per-user identity behind an SSO proxy. The proxy authenticates with a token declared proxy: true (never admin; its scopes or roles are the ceiling of every person behind it) and names the person in a header; the server believes the header only from trusted_addresses and on that token. The groups map to roles through group_roles. A running server picks up a change without a restart.",
		}},
	{Path: "auth.proxy_identity.trusted_addresses", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Example: "[192.0.2.10/32]",
		Description: "CIDRs (or addresses) of the proxy's TCP peer; required. A /0 prefix is refused and loopback is not implied. X-Forwarded-For is never used."},
	{Path: "auth.proxy_identity.user_header", Scope: settingschema.ScopeServer, Type: "string", Default: `""`,
		Description: "Header carrying the person's name; required. The proxy must overwrite it on every inbound request. At most 128 bytes, printable, no angle brackets."},
	{Path: "auth.proxy_identity.groups_header", Scope: settingschema.ScopeServer, Type: "string", Default: `""`,
		Description: "Header carrying the person's groups (at most 64 of 128 bytes); without it nobody maps to a role."},
	{Path: "auth.proxy_identity.groups_separator", Scope: settingschema.ScopeServer, Type: "string", Default: `","`,
		Description: "Separator of the groups header."},
	{Path: "auth.proxy_identity.require_user", Scope: settingschema.ScopeServer, Type: "bool", Default: "true",
		Description: "Every request on the proxy token must name a person the server believes (from trusted_addresses, with the user header), or it is refused with 401; the token is never a principal itself, and on a public path it brings none. false serves such a request as the proxy token's own."},
	{Path: "auth.proxy_identity.group_roles", Scope: settingschema.ScopeServer, Type: "map", Default: "{}", Example: "staff: [runbook-editor]",
		Description: "Group name to the roles it grants. A person's permissions are the union of their groups' roles and of any grants (group_grants, a grants hook), clamped by the proxy token's own; nothing granted is a 403. May be empty when group_grants is set or a grants hook is declared.",
		Previous: []string{
			"Group name to the roles it grants. A person's permissions are the union of their groups' roles, clamped by the proxy token's own; no mapped group is a 403.",
		}},
	{Path: "auth.proxy_identity.group_grants", Scope: settingschema.ScopeServer, Type: "map", Default: "{}", Example: "prefix: \"kb:\"",
		Description: "The group-name convention: a group named <prefix><kb>[/<map>]:<r|rw> grants content access to that KB (or map) without a role, clamped by the proxy token, never secrets nor artifact writes. Absent: off."},
	{Path: "auth.proxy_identity.group_grants.prefix", Scope: settingschema.ScopeServer, Type: "string", Default: `""`,
		Description: "Required in group_grants: what a group name starts with to be read as a grant; 1 to 64 printable characters, no whitespace, < or >."},
	{Path: "auth.resource_metadata", Scope: settingschema.ScopeServer, Type: "map", Default: "{}", Restart: false,
		Example:     "public_url: https://kb.example.com\nauthorization_servers: [https://login.example.com/realms/staff]\nscopes_supported: [openid, profile]",
		Description: "Where an MCP client behind single sign-on logs in (RFC 9728). Set it when a proxy in front of the server checks the tokens of an identity provider: the server publishes these values to anyone, and never checks those tokens itself. A running server picks up a change without a restart."},
	{Path: "auth.resource_metadata.public_url", Scope: settingschema.ScopeServer, Type: "string", Default: `""`,
		Description: "The address clients use, https://host[:port] in lower case, with no path and no default port; required. It must be the one written in the clients."},
	{Path: "auth.resource_metadata.authorization_servers", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Example: "[https://login.example.com/realms/staff]",
		Description: "The issuer addresses of the identity provider, exactly as it publishes them, 1 to 8; required."},
	{Path: "auth.resource_metadata.scopes_supported", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Example: "[openid, profile]",
		Description: "The scopes a client asks for at login: only those the login needs, and not offline_access. Empty: the client decides."},
	{Path: "auth.rate_limit", Scope: settingschema.ScopeServer, Type: "map", Default: "{failures: 20, window: 5m}", Restart: false,
		Example:     "failures: 20\nwindow: 5m\nshared_addresses: [192.0.2.0/24]",
		Description: "The brake on failed authentications: off, or a mapping of failures, window and shared_addresses. It counts distinct refused bearers per peer address (the TCP peer; X-Forwarded-For is never used, an IPv6 peer is keyed by its /64) and, past the threshold, locks the address until the window ends. A reverse proxy or an ingress shares one peer address for every user and belongs in shared_addresses. YAML only (the environment keeps the defaults). A running server picks up a change without a restart."},
	{Path: "auth.rate_limit.failures", Scope: settingschema.ScopeServer, Type: "int", Default: "20", Example: "20",
		Description: "How many distinct refused bearers from one address lock it, 1 to 100000. One stale token retried many times counts once."},
	{Path: "auth.rate_limit.window", Scope: settingschema.ScopeServer, Type: "duration", Default: "5m", Example: "5m",
		Description: "How long the failures of an address are remembered and, at most, how long a lock lasts, 1s to 24h."},
	{Path: "auth.rate_limit.shared_addresses", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Example: "[192.0.2.0/24]",
		Description: "CIDRs (or addresses) many users sit behind, such as a reverse proxy or an ingress: a connection from one is never counted and never locked. Loopback and auth.proxy_identity.trusted_addresses are always exempt. A /0 prefix is refused; auth.rate_limit: off turns the brake off."},
	{Path: "auth.reload_interval", Scope: settingschema.ScopeServer, Type: "duration", Default: "30s", Restart: true, Example: "30s",
		Description: "How often a running server looks at the config file for a changed auth section (tokens, roles) and applies it without a restart. 0 stops the polling; SIGHUP reloads at any time. A reload that fails validation, or that changes the auth mode, is refused and the tokens in force are kept."},

	{Path: "kbs", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Env: "CARTOGRAPHER_KB_REMOTES", Restart: true,
		Example:     "- remote: https://git.example.com/user/kb-a.git\n  name: kb-a",
		Description: "The KBs to clone and mount: each entry has a remote. A KB that is a folder under data is discovered and needs no entry. KBs from CARTOGRAPHER_KB_REMOTES are added to this list (bare remotes: name and branch need the file).",
		Previous: []string{
			"The KBs to mount: each entry has a path or a remote. KBs from the environment and flags are added to this list.",
			"The KBs to clone and mount: each entry has a remote. A KB that is a folder under data is discovered and needs no entry. KBs from CARTOGRAPHER_KB_REMOTES are added to this list.",
		}},
	{Path: "kbs[].remote", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Example: "https://git.example.com/user/kb-a.git",
		Description: "Git remote a KB is cloned from, under data. A KB with a remote syncs with it; one without never contacts anything.",
		Previous: []string{
			"Git remote a KB is cloned from, under data.",
		}},
	{Path: "kbs[].name", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Example: "kb-a",
		Description: "KB name, in place of the one derived from the remote. It drives the endpoint, the token scopes, the clone directory and the names of the KB's files in credentials_dir.",
		Previous: []string{
			"KB name, in place of the one derived from the path or remote. It drives the endpoint, the token scopes, the clone directory and the token and age-key file conventions.",
			"KB name, in place of the one derived from the remote. It drives the endpoint, the token scopes, the clone directory and the token and age-key file conventions.",
		}},

	{Path: "kbs[].branch", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Restart: true, Example: "try-cartographer",
		Description: "Branch this server alone commits and pushes to, in place of the KB's own branch setting (which is then not read); the first push creates it. Empty keeps the KB's setting, and without one the remote's default branch. Only here, in the file: CARTOGRAPHER_KB_REMOTES has no per-entry option."},

	{Path: "kbs[].allow_foreign", Scope: settingschema.ScopeServer, Type: "bool", Default: "false", Restart: true, Example: "true",
		Description: "Serve this KB although it is a code repository that holds only the skeleton of a KB. A tree is foreign when its root holds a code manifest (go.mod, package.json, Cargo.toml, pyproject.toml and the like) and neither instructions.md nor settings.yaml; one with no concept page under data/ is not mounted, reason foreign_tree. Set it to mount a code repository's data/ as a KB. An entry with a name and no remote is the override of the discovered folder of that name. Only here, in the file."},

	{Path: "git.identities", Scope: settingschema.ScopeServer, Type: "map", Default: "{}", Restart: true, Example: "kb-a: Ada Example <ada@work.example.com>\ndefault: Ada Example <ada@example.com>",
		Description: "The git identity, Name <email>, the server commits as, per KB name; the key default stands for every KB without an entry. A present empty entry means that KB has none and commits as the server identity. The identities are the author and the committer of the commits the server makes with no writer of their own (the unattended repair, merges, conflict resolution) and of a write whose client sends no valid Cartographer-Author. Set one when the remote's forge rejects commits whose author or committer is not one of its accounts. Without an entry the server identity applies, Cartographer <cartographer@host>.",
		Previous:    []string{"The identity of git.identity, per KB name; the key default stands for every KB without an entry. A present empty entry means that KB has none and commits as the server identity."}},
	{Path: "git.identities_only", Scope: settingschema.ScopeServer, Type: "bool", Default: "false", Restart: true,
		Description: "Every commit the server makes, writes included, has the configured identity of the KB (git.identities) as author and committer, and the Cartographer-Author of a request is ignored. For a server with one service account whose forge accepts only that account. Who wrote stays in the Cartographer-Token trailer. It needs git.identities.default, and no empty or invalid entry, or the server does not start."},

	{Path: "audit.log", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Env: "CARTOGRAPHER_AUDIT_LOG", Restart: true,
		Description: "Path of the append-only operation log, which is always on and signed with audit.key from credentials_dir (generated at the first start). Empty keeps it at <data>/audit/audit.log.",
		Previous: []string{
			"Path of the append-only operation log. Empty turns the audit trail off.",
		}},
	{Path: "audit.mode", Scope: settingschema.ScopeServer, Type: "string", Values: "best_effort | required", Default: "best_effort", Restart: true,
		Description: "With best_effort a failed append is logged and the call carries on, and a log or key the server cannot open is a warning at start; with required the call is rejected before the tool runs, and the server does not start without its signed log.",
		Previous: []string{
			"With best_effort a failed append is logged and the call carries on; with required the call is rejected before the tool runs.",
		}},
	{Path: "audit.max_segment_bytes", Scope: settingschema.ScopeServer, Type: "int", Values: "bytes; 0 keeps the default", Default: "67108864", Restart: true,
		Description: "Size after which the active log segment is rotated (64 MiB by default), so retention has segments to delete.",
		Previous: []string{
			"Size after which the active log segment is rotated.",
		}},
	{Path: "audit.archive_dir", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Restart: true,
		Description: "Directory of rotated segments; empty keeps them beside the log."},
	{Path: "audit.retention_days", Scope: settingschema.ScopeServer, Type: "int", Values: "days; 0 keeps everything", Default: "90", Restart: true,
		Description: "Rotated segments older than this are deleted once their checkpoint is written."},

	{Path: "components", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Restart: true,
		Example:     "- kind: surveyor\n  name: nightly\n  kbs: [kb-a]\n  min_replicas: 1",
		Description: "The components the server expects to hear from. A declared Surveyor with fewer live replicas than min_replicas is degraded, one with none is silent (an alarm in the components view; /health and /ready do not change); for the first minutes after a start it is starting. Absent or empty: no expectation and no alarm. YAML only (a list of mappings has no environment or flag form), and the Helm chart does not render it yet."},
	{Path: "components[].kind", Scope: settingschema.ScopeServer, Type: "string", Values: "surveyor", Default: `""`, Restart: true,
		Description: "What is expected. Only surveyor in this release; an unknown kind refuses the start."},
	{Path: "components[].name", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Restart: true,
		Description: "The Surveyor's perimeter (lowercase letters, digits and dashes, up to 40), unique per kind."},
	{Path: "components[].kbs", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Restart: true,
		Description: "The KBs the component must cover; each must be a mounted KB, so a typo cannot silence the alarm."},
	{Path: "components[].min_replicas", Scope: settingschema.ScopeServer, Type: "int", Values: "1 to 16", Default: "1", Restart: true,
		Description: "Live replicas below which the component is degraded."},

	{Path: "registry.kb", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Restart: true,
		Description: "The KB whose kb-entry pages list the KBs to serve. YAML only."},
	{Path: "registry.interval", Scope: settingschema.ScopeServer, Type: "duration", Values: "at least 5s", Default: "30s", Restart: true,
		Description: "How often the registry is meant to be read again."},
	{Path: "registry.remotes", Scope: settingschema.ScopeServer, Type: "list", Values: "URL or path prefixes", Default: "[]", Restart: true,
		Example:     "- https://git.example.com/projects",
		Description: "The remote prefixes an entry may name. Required."},

	{Path: "hooks", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Restart: true,
		Example:     "- name: acme/review\n  point: write_veto\n  plugin: acme\n  url: https://hooks.example.com/veto\n  credential: acme-review.token\n  failure_policy: fail_closed",
		Description: "The hook points the server calls, one HTTP webhook each (protocol version 1). A hook can supply an input or deny: the core decides first and a hook can only turn an allow into a deny. The exception is a grants hook, which supplies permissions bounded by the proxy token's. An entry is active only when its plugin is pinned in plugins. Empty or absent: the server behaves as without hooks. YAML only.",
		Previous: []string{
			"The hook points the server calls, one HTTP webhook each (protocol version 1). A hook can supply an input or deny, never allow: the core decides first and a hook can only turn an allow into a deny. An entry is active only when its plugin is pinned in plugins. Empty or absent: the server behaves as without hooks. YAML only.",
		}},
	{Path: "hooks[].name", Scope: settingschema.ScopeServer, Type: "string", Values: "<plugin>/<name>", Default: `""`, Restart: true,
		Description: "The hook's name, namespaced by its plugin (lowercase letters, digits and dashes), unique."},
	{Path: "hooks[].point", Scope: settingschema.ScopeServer, Type: "string", Values: "write_veto | audit_sink | secret_resolver | identity | grants", Default: `""`, Restart: true,
		Description: "The point of the core the hook serves."},
	{Path: "hooks[].plugin", Scope: settingschema.ScopeServer, Type: "string", Default: `""`, Restart: true,
		Description: "The plugin that provides the hook; it must be the namespace of name and pinned (and enabled) in plugins."},
	{Path: "hooks[].url", Scope: settingschema.ScopeServer, Type: "string", Values: "https URL, or http to a loopback host", Default: `""`, Restart: true,
		Description: "Where the envelope is POSTed. TLS is verified, a redirect is never followed, credentials in the URL are refused."},
	{Path: "hooks[].credential", Scope: settingschema.ScopeServer, Type: "string", Values: "file name in credentials_dir", Default: `""`, Restart: true,
		Description: "The file of the credentials directory holding the bearer sent as Authorization. A missing or empty file stops the start. Never the secret itself."},
	{Path: "hooks[].timeout", Scope: settingschema.ScopeServer, Type: "duration", Values: "up to 10s", Default: "2s", Restart: true,
		Description: "Deadline of the whole call, connect and body read included."},
	{Path: "hooks[].failure_policy", Scope: settingschema.ScopeServer, Type: "string", Values: "fail_open | fail_closed", Default: `""`, Restart: true,
		Description: "Required, no default: what a timeout, connection error, non-2xx, unparsable body or wrong version means. fail_closed denies, fail_open continues and records the failure. A secret_resolver and a grants hook must be fail_closed; for a grants hook it means no external grants, not a refused request. After 5 consecutive failures the hook is skipped for 30s with the same policy applied.",
		Previous: []string{
			"Required, no default: what a timeout, connection error, non-2xx, unparsable body or wrong version means. fail_closed denies, fail_open continues and records the failure. A secret_resolver must be fail_closed. After 5 consecutive failures the hook is skipped for 30s with the same policy applied.",
		}},
	{Path: "hooks[].mode", Scope: settingschema.ScopeServer, Type: "string", Values: "enforce | dry_run", Default: "enforce", Restart: true,
		Description: "With dry_run the server calls the hook and records what it would have decided without blocking or failing closed."},
	{Path: "hooks[].kbs", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Restart: true,
		Description: "For write_veto only: the KBs the hook is consulted for; empty means every KB."},
	{Path: "hooks[].batch_size", Scope: settingschema.ScopeServer, Type: "int", Values: "1 to 1000", Default: "100", Restart: true,
		Description: "For audit_sink only: audit entries per delivery."},
	{Path: "hooks[].blocking", Scope: settingschema.ScopeServer, Type: "bool", Default: "false", Restart: true,
		Description: "For audit_sink only: wait for the hook to acknowledge an attempt before the call runs. A footgun: a slow sink slows every call."},
	{Path: "hooks[].cache_ttl", Scope: settingschema.ScopeServer, Type: "duration", Values: "up to 600s (grants: 300s)", Default: "60s", Restart: true,
		Description: "For secret_resolver, identity and grants only: how long an answer is reused (grants: up to 300s).",
		Previous: []string{
			"For secret_resolver and identity only: how long an answer is reused.",
		}},
	{Path: "hooks[].headers", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Restart: true,
		Description: "For identity only: request header names handed to the hook (at most 8; Authorization and Proxy-Authorization are refused)."},

	{Path: "plugins_dir", Scope: settingschema.ScopeServer, Type: "string", Values: "absolute path", Default: `""`, Restart: true,
		Description: "The read-only store the pinned plugins are read from: <dir>/<name>/<digest>/, filled by cartographer plugin vendor. The server never writes into it and never fetches. Required when plugins is set. YAML only."},
	{Path: "plugins", Scope: settingschema.ScopeServer, Type: "map", Default: "{}", Restart: true,
		Description: "Plugins whose server side (and atlas side: the Atlas branding) this server loads, by plugin name: the digest pinned here is the only consent. At start a tree whose digest differs, or a plugin that is missing, has neither a server nor an atlas side or cannot load here, stops the server with the plugin named; a changed plugin needs a new digest and a restart. Empty: the server loads no plugin. YAML only."},
	{Path: "plugins.{name}.digest", Scope: settingschema.ScopeServer, Type: "string", Values: "64 lowercase hex", Default: `""`, Restart: true,
		Description: "Tree digest of the approved plugin, as printed by cartographer plugin vendor. Required."},
	{Path: "plugins.{name}.enabled", Scope: settingschema.ScopeServer, Type: "bool", Default: "true", Restart: true,
		Description: "Set to false to skip the pin: the tree is not read, but the name and digest are still validated.",
		Previous:    []string{"Set to false to skip the pin without loading or checking it."}},
	{Path: "plugins.{name}.settings", Scope: settingschema.ScopeServer, Type: "map", Default: "{}", Restart: true,
		Description: "Scalar settings handed to the plugin, typed by the settings its manifest declares."},
	{Path: "plugins.{name}.kbs", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Restart: true,
		Description: "Server scripts only: the mounted KBs the plugin's server.star tools are served on, one list of KB names. Required for a plugin whose server side has server.star (no KB, no tool); refused for one without it. A name that is no mounted KB stops the start. YAML only."},
	{Path: "plugins.{name}.allow_hosts", Scope: settingschema.ScopeServer, Type: "list", Values: "host or *.suffix", Default: "[]", Restart: true,
		Description: "Server scripts only: hosts the script may reach besides the manifest's net, in the grammar of a manifest net entry. Needs operator_hosts: true on the plugin's server side, else the start fails. YAML only."},
	{Path: "plugins.{name}.allow_private_hosts", Scope: settingschema.ScopeServer, Type: "list", Values: "exact host, at most 16", Default: "[]", Restart: true,
		Description: "Server scripts only: exact hosts that may resolve to a private or loopback address. Each must also be listed under net_private in the plugin's server side, else the start fails. YAML only."},
	{Path: "plugins.{name}.allow_insecure_http", Scope: settingschema.ScopeServer, Type: "bool", Default: "false", Restart: true,
		Description: "Server scripts only: lets the script use http (not https) to hosts its effective net list already allows. YAML only."},
	{Path: "plugins.{name}.call_timeout", Scope: settingschema.ScopeServer, Type: "duration", Values: "1s to 5m", Default: "the tool timeout", Restart: true,
		Description: "Server scripts only: the deadline of one tool call, counted from the request and covering the wait for a script slot. YAML only."},
	{Path: "plugins.{name}.atlas_page", Scope: settingschema.ScopeServer, Type: "bool", Default: "false", Restart: true,
		Description: "Serve the page/ of the plugin's atlas side in the Atlas, sandboxed on an opaque origin; without it the page is never served. YAML only."},

	{Path: "web.enabled", Scope: settingschema.ScopeServer, Type: "bool", Default: "true", Env: "CARTOGRAPHER_WEB_ENABLED", Flag: "--web-enabled", Restart: true, Example: "true",
		Description: "Serve the read-only Atlas UI at /ui/ and its API at /api/ui/v1 in HTTP mode. false removes both routes."},

	{Path: "tls.enabled", Scope: settingschema.ScopeServer, Type: "bool", Default: "false", Env: "CARTOGRAPHER_TLS_ENABLED", Flag: "--tls-enabled", Restart: true, Example: "false",
		Description: "Serve the HTTP listener over TLS 1.3 only, with the certificate and key files tls.crt and tls.key of credentials_dir (never inline). The public listener is TLS-only: plain HTTP on it is refused, and nothing is redirected. A missing or mismatched certificate stops the start. HSTS is sent only over TLS. tls.health_addr is the loopback listener of /health and /ready; no plain-HTTP option exists."},
	{Path: "tls.health_addr", Scope: settingschema.ScopeServer, Type: "string", Values: "loopback host:port | off", Default: "127.0.0.1:<public port + 1>", Restart: true,
		Description: "The loopback listener that answers only GET and HEAD of /health and /ready when tls.enabled, for the local probes. Default: 127.0.0.1 on the public port plus one (a public port of 0 or 65535 requires the key). Must be a loopback host:port different from the public address; off runs no health listener. YAML only."},
	{Path: "tls.hsts_max_age", Scope: settingschema.ScopeServer, Type: "duration", Default: "4380h", Restart: true, Example: "4380h",
		Description: "The max-age of the Strict-Transport-Security header, sent on every response over TLS and never on a plain one (no includeSubDomains, no preload). 0 turns it off. YAML only."},
	{Path: "tls.reload_interval", Scope: settingschema.ScopeServer, Type: "duration", Default: "30s", Restart: true, Example: "30s",
		Description: "How often a running server looks at tls.crt and tls.key for a change. 0 stops the poll; SIGHUP always reloads. YAML only."},

	{Path: "feedback.destination", Scope: settingschema.ScopeServer, Type: "string", Values: "github | off | URL template with {kind}, {title}, {body}", Default: "github", Env: "CARTOGRAPHER_FEEDBACK_DESTINATION", Restart: true, Example: "github",
		Description: "Where agent bug and idea reports go. github opens a prefilled issue on the public repository; off removes the offer lines from the served instructions and the hint on internal errors; an https:// URL template (it must contain {title}) points agents at an internal tracker. Nothing is ever sent by the server."},

	{Path: "api.enabled", Scope: settingschema.ScopeServer, Type: "bool", Default: "false", Env: "CARTOGRAPHER_API_ENABLED", Flag: "--api-enabled", Restart: true, Example: "false",
		Description: "Serve the public read-only API at /api/v1 in HTTP mode, independent of web.enabled. Off by default: nothing is exposed until set."},
	{Path: "api.cors_origins", Scope: settingschema.ScopeServer, Type: "list", Default: "[]", Restart: true,
		Description: "Browser origins allowed to read /api/v1, each scheme://host[:port] (http or https, no path, no *). Empty allows none."},
	{Path: "api.max_streams_per_token", Scope: settingschema.ScopeServer, Type: "int", Values: "1 or more, at most api.max_streams", Default: "4", Restart: true,
		Description: "Concurrent event streams one token may hold open on /api/v1."},
	{Path: "api.max_streams", Scope: settingschema.ScopeServer, Type: "int", Values: "at least api.max_streams_per_token", Default: "64", Restart: true,
		Description: "Concurrent event streams the server holds open on /api/v1."},
}}

// ExampleHeader is the comment at the top of the generated config.example.yaml.
const ExampleHeader = `Example configuration for "cartographer serve --config config.yaml".
Generated from the settings schema (internal/config/schema.go) by "make settings-example": edit the schema, not this file.
Every key is optional. Precedence, highest first: flag, environment variable, this file, default.`

// KBKeys are the settings a KB carries in its settings.yaml (D746), and only
// there (D906): how the KB behaves, whoever serves it, the same for every server
// that mounts it, so there is no kbs[] form of them to disagree. They are
// rendered into the comments of a KB's settings.yaml (KBSettingsSchema); the kb
// package accepts and checks them (TestKBSettingsKeysMatchSchema pins the two
// tables together).
var KBKeys = []settingschema.Key{
	{Path: "usage_stale_days", Scope: settingschema.ScopeKB, Type: "int", Values: "7 or more", Default: "42",
		Description: "Days a skill or agent may go unused by every client before kb_status.usage counts it as stale. A value under 7 is raised to 7 with a warning; there is no value that turns the signal off.",
		Previous: []string{
			"Days a skill or agent may go unused by every client before artifact_unused reports it.",
			"Days a skill or agent may go unused by every client before artifact_unused reports it. A value under 7 is raised to 7 with a warning; there is no value that turns the finding off.",
		}},
	{Path: "artifact_prefix", Scope: settingschema.ScopeKB, Type: "string", Values: "lowercase letters, digits and hyphens", Default: `""`,
		Description: "Scope word every skill and agent of this KB must start with, followed by a hyphen: acme requires acme-review-mr. A skill or agent without it is an artifact_unprefixed finding, and a write that introduces one is refused. Empty or absent: nothing is checked."},
	{Path: "branch", Scope: settingschema.ScopeKB, Type: "string", Default: `""`,
		Description: "Branch Cartographer commits and pushes to, in place of the remote's default one; the first push creates it. Empty or absent: the remote's default branch. Only the settings.yaml committed on the remote's default branch counts: a change made on any other branch has no effect until it reaches the default one."},
	{Path: "depends_on", Scope: settingschema.ScopeKB, Type: "list", Default: "[]",
		Description: "The KBs this KB needs, bound together with it. Each item has the name the other KB is mounted under on the server and its git remote; the remote is the guard, so a KB mounted under that name with another origin is not taken for it. Only the settings.yaml committed on the remote's default branch counts. An item that is malformed is ignored and reported.",
		Example:     "- name: core-kb\n  remote: git.example.com/org/core-kb"},
	{Path: "contains", Scope: settingschema.ScopeKB, Type: "list", Default: "[]",
		Description: "The KBs this KB groups. Each item has the name the other KB is mounted under on the server and its git remote; the remote is the guard, so a KB mounted under that name with another origin is not taken for it. A grouping only: nothing is fetched, bound or inherited because of it. Only the settings.yaml committed on the remote's default branch counts. An item that is malformed is ignored and reported.",
		Example:     "- name: child-kb\n  remote: git.example.com/org/child-kb"},
	{Path: "remote_path_prefixes", Scope: settingschema.ScopeKB, Type: "list", Default: "[]",
		Description: "Absolute path prefixes of the remote hosts this KB documents. The machine_path lint check does not flag a path under one, wherever it appears (prose, list, table); the match is by path segment, so /home/user/services covers /home/user/services/app and not /home/user/servicesX. An item that is not an absolute path, has a . or .. segment, or is a home root or above (/home, /home/user, /Users/user, /root, C:\\Users\\user: it would switch the check off for client-local paths) is ignored and reported. Absent: nothing changes.",
		Example:     "- /home/user/services",
		Previous:    []string{"Absolute path prefixes of the remote hosts this KB documents. The machine_path lint check does not flag a path under one, wherever it appears (prose, list, table); the match is by path segment, so /home/user/services covers /home/user/services/app and not /home/user/servicesX. An item that is not an absolute path is ignored and reported. Absent: nothing changes."}},
	{Path: "descent", Scope: settingschema.ScopeKB, Type: "string", Values: "full | projected", Default: "full",
		Description: "Whether this KB consents to be projected to the readers of the KBs that depend on it who cannot read it: full (the default) or projected. projected: the ancestor's directives and marked skills reach the readers of its dependents who cannot read it. Only the settings.yaml committed on the remote's default branch counts. Another value is ignored and reported.",
		Previous:    []string{"Whether this KB consents to be projected to the readers of the KBs that depend on it who cannot read it: full (the default) or projected. For now the key only declares the consent: nothing reads it yet. Only the settings.yaml committed on the remote's default branch counts. Another value is ignored and reported."}},
	{Path: "personal_data", Scope: settingschema.ScopeKB, Type: "string", Values: "warn | block | off", Default: "warn",
		Description: "What this KB does about personal data (an email address, an IBAN or an Italian fiscal code) in a page: warn (the default) lets the write pass and reports the finding in the result and in lint; block refuses a write that introduces one, naming the kind and the location, never the value; off evaluates nothing. The working copy's settings.yaml counts, not the default branch's. Another value is ignored and reported."},
	{Path: "language", Scope: settingschema.ScopeKB, Type: "string", Values: "en | it | es | fr | de | pt", Default: "en",
		Description: "Language this KB is written in: en (the default), it, es, fr, de or pt, in lowercase, with no region tag. When a search falls back to matching any term, the function words of this language and of English are not searched. The working copy's settings.yaml counts, not the default branch's. Another value is ignored and reported, and en is used.",
		Previous:    []string{"Language this KB is written in: en (the default), it, es, fr, de or pt, in lowercase, with no region tag. The working copy's settings.yaml counts, not the default branch's. Another value is ignored and reported, and en is used."}},
}

// kbKeyHome is the reason given for a KB-scope key met in kbs[] (D906).
const kbKeyHome = "a KB's behaviour is carried by the KB, the same on every server that mounts it; the server file keeps name, remote and, for this server alone, a branch override (kbs[].branch)"

// Retired is the registry of the server config.yaml keys that were removed
// (D903): each is ignored with a warning that names what to use, and dropped
// when the file is realigned. Plans that remove more keys add them here.
var Retired = settingschema.Registry{Removed: []settingschema.Removed{
	{Path: "git.autocommit", Plan: 903, Env: "CARTOGRAPHER_GIT_AUTOCOMMIT", Flag: "--git-autocommit", Note: "every write is one commit, whatever the configuration"},
	{Path: "git.sync", Plan: 903, Env: "CARTOGRAPHER_GIT_SYNC", Flag: "--git-sync", Note: "a KB with a remote syncs, a KB without one never contacts anything"},
	{Path: "git.in_window", Plan: 903, Env: "CARTOGRAPHER_SYNC_IN_WINDOW", Note: "it is a constant, 30s"},
	{Path: "git.out_debounce", Plan: 903, Env: "CARTOGRAPHER_SYNC_OUT_DEBOUNCE", Note: "it is a constant, 3s; on Cloud Run every push is made before the write returns"},
	{Path: "git.profile", Plan: 903, Env: "CARTOGRAPHER_GIT_PROFILE", Refuse: "server", Note: kb.ServerProfileRemoved},
	{Path: "git.base_branch", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "git.working_branch", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "git.forge", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "git.github_owner", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "git.github_repository", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "git.github_api_url", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "git.github_token_env", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].path", Plan: 903, Note: "a KB without a remote is a folder under data, which is discovered; for a one-off mount use the --kb flag"},
	{Path: "kbs[].git_profile", Plan: 903, Refuse: "server", Note: kb.ServerProfileRemoved},
	{Path: "kbs[].git_base_branch", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].git_working_branch", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].git_forge", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].github_owner", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].github_repository", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].github_api_url", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].github_token_env", Plan: 903, Note: kb.ServerProfileRemoved},
	{Path: "kbs[].git_branch", Plan: 903, Replacement: "kbs[].branch (this server only) or branch in the KB's settings.yaml (the team's, committed on the default branch)", RefuseAny: true},
	{Path: "git.author_name", Plan: 904, Replacement: "git.identities.default", Note: kb.AuthorSettingRemoved + "; the realignment writes git.identities.default from git.author_name and git.author_email"},
	{Path: "git.author_email", Plan: 904, Replacement: "git.identities.default", Note: kb.AuthorSettingRemoved + "; the realignment writes git.identities.default from git.author_name and git.author_email"},
	{Path: "git.committer_name", Plan: 904, Note: kb.AuthorSettingRemoved},
	{Path: "git.committer_email", Plan: 904, Note: kb.AuthorSettingRemoved},
	{Path: "kbs[].author_name", Plan: 904, Replacement: "git.identities", Note: kb.AuthorSettingRemoved},
	{Path: "kbs[].author_email", Plan: 904, Replacement: "git.identities", Note: kb.AuthorSettingRemoved},
	{Path: "kbs[].committer_name", Plan: 904, Note: kb.AuthorSettingRemoved},
	{Path: "kbs[].committer_email", Plan: 904, Note: kb.AuthorSettingRemoved},
	{Path: "auth.tokens[].author_name", Plan: 904, Note: kb.AuthorSettingRemoved + "; the token's id is a trailer of the commit"},
	{Path: "auth.tokens[].author_email", Plan: 904, Note: kb.AuthorSettingRemoved + "; the token's id is a trailer of the commit"},
	{Path: "git.ssh_key", Plan: 905, Replacement: "default.ssh in credentials_dir", Note: "a key for one KB is <kb>.ssh"},
	{Path: "kbs[].ssh_key", Plan: 905, Replacement: "<kb>.ssh in credentials_dir"},
	{Path: "git.known_hosts", Plan: 905, Replacement: "known_hosts in credentials_dir", Note: "one file for every remote"},
	{Path: "kbs[].known_hosts", Plan: 905, Replacement: "known_hosts in credentials_dir", Note: "one file for every remote"},
	{Path: "git.token_dir", Plan: 905, Env: "CARTOGRAPHER_GIT_TOKEN_DIR", Replacement: "<kb>.token or default.token in credentials_dir"},
	{Path: "sops.age_key_file", Plan: 905, Env: "CARTOGRAPHER_SOPS_AGE_KEY_FILE", Replacement: "default.age in credentials_dir"},
	{Path: "sops.age_key_dir", Plan: 905, Env: "CARTOGRAPHER_SOPS_AGE_KEY_DIR", Replacement: "<kb>.age in credentials_dir"},
	{Path: "kbs[].sops_age_key_file", Plan: 905, Replacement: "<kb>.age in credentials_dir"},
	{Path: "kbs[].artifact_signing_seed", Plan: 905, Replacement: "<kb>.signing in credentials_dir", Note: "the file holds the hexadecimal seed; there is no default.signing"},
	{Path: "audit.key_seed", Plan: 905, Env: "CARTOGRAPHER_AUDIT_KEY", Replacement: "audit.key in credentials_dir", Note: "a missing one is generated at the first start"},
	{Path: "kbs[].allow_artifact_write", Plan: 906, Note: kb.ArtifactWriteAlwaysOn},
	{Path: "kbs[].allow_template_write", Plan: 906, Note: kb.ArtifactWriteAlwaysOn},
	{Path: "kbs[].mcp_allowlist", Plan: 906, Note: kb.MCPAllowlistRemoved},
	{Path: "kbs[].secrets", Plan: 906, Note: kb.SecretsDerived},
	{Path: "kbs[].auto_repair", Plan: 907, Note: kb.DoctorKeysRemoved},
	{Path: "kbs[].repair_on_write", Plan: 907, Note: kb.DoctorKeysRemoved},
	{Path: "kbs[].write_gate", Plan: 907, Note: kb.WriteGateRemoved},
	{Path: "kbs[].doctor_auto_interval", Plan: 907, Note: kb.DoctorKeysRemoved},
	{Path: "kbs[].doctor_interval", Plan: 907, Note: kb.DoctorKeysRemoved},
	{Path: "kbs[].doctor_mode", Plan: 907, Note: kb.DoctorKeysRemoved},
	{Path: "kbs[].doctor_budget", Plan: 907, Note: kb.DoctorKeysRemoved},
	{Path: "kbs[].usage_stale_days", Plan: 906, Replacement: "usage_stale_days in the KB's settings.yaml", Note: kbKeyHome},
	// Never a server key, but kbs[] decodes into KBSpec, which carries the field: without a row the value is dropped in silence. No decision numbers it; 906 (a KB's behaviour lives in its file) is the closest.
	{Path: "kbs[].artifact_prefix", Plan: 906, Replacement: "artifact_prefix in the KB's settings.yaml", Note: kbKeyHome},
	{Path: "init", Plan: 906, Flag: "--init", Note: "a KB that does not exist is an error: create it with `cartographer kb create`"},
	{Path: "tools.profile", Plan: 906, Env: "CARTOGRAPHER_TOOLS_PROFILE", Flag: "--tools-profile", FlagValue: true, Note: "tools/list always shows the core set, and the other tools stay callable by name"},
	{Path: "mcp.allowed_origins", Plan: 906, Env: "CARTOGRAPHER_MCP_ALLOWED_ORIGINS", Note: "a request with an Origin header is accepted only when the origin's host and port are the request's Host; one without an Origin header is accepted"},
	{Path: "kb_aliases", Plan: 906, Note: "the old names of renamed KBs live in .cartographer/state.json under data, written by `kb rename`; the realignment moves the list there"},
	// Keys older releases read and the code no longer parses at all (#2000): without a row they were ignored in silence, and the unknown-key check would call them typos.
	{Path: "search", Plan: 135, Note: "semantic search and the Ollama embedding backend are gone (D135); the keyword index needs no setting"},
	{Path: "mcp.mount_mode", Plan: 325, Note: "every HTTP server serves the one routed mount at /mcp/routed (D288, removed by D325)"},
	{Path: "mcp.tool_prefix_mode", Plan: 325, Note: "tools are never prefixed (D288, removed by D325)"},
	{Path: "kbs[].tool_prefix", Plan: 325, Note: "tools are never prefixed (D288, removed by D325)"},
	{Path: "peers", Plan: 586, Note: "agent-to-agent messaging (beta, reverted by PR #586) no longer exists"},
}, Moved: []settingschema.Moved{
	// git.identity said what git.identities.default says (D1725).
	{From: "git.identity", To: "git.identities.default", Description: "The git identity, Name <email>, the server commits as in every KB without its own entry in git.identities: the author and the committer of the commits it makes with no writer of their own (the unattended repair, merges, conflict resolution) and of a write whose client sends no valid Cartographer-Author. Set it when the remote's forge rejects commits whose author or committer is not one of its accounts. Empty keeps the server identity, Cartographer <cartographer@host>."},
}}
