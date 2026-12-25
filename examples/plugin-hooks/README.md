# example-governance

A minimal plugin that connects Meridian to two systems a company runs: an external audit store (a SIEM) through the
`audit_sink` hook and an external vault through the `secret_resolver` hook (`docs/hooks.md`). Copy it as a starting
point.

| Path | What it is |
|---|---|
| `plugin/cartographer-plugin.yaml` | The plugin: a manifest with a server side that lists its two hook points, and nothing else |
| `meridian.yaml` | The lines to add to Meridian's config: the pin and the two `hooks:` entries |
| `service/` | The hook service, a small Go HTTP server; `storeEvents` and `lookupSecret` are the two functions to replace with the SIEM and vault calls |

## Why a plugin at all

Meridian runs no plugin code: the hooks are HTTP services the operator wires in `hooks:`. The plugin is the consent:
a hook is active only when its plugin (the `<plugin>/` of the hook's name) is pinned by digest and loaded **on the
server side**. So the manifest needs `components: {server: {hooks: [audit_sink, secret_resolver]}}` and no file: the
list names the points the plugin implements, and a `hooks:` entry for another one stops the start. A plugin with an atlas side only is
pinned and loaded, but it serves no hook: the start stops with `hook "<name>": plugin "<plugin>" is not an approved
plugin that serves audit_sink` (`TestExampleHooksPluginServesItsHooks`).

## Run it

```
cartographer plugin vendor examples/plugin-hooks/plugin --to /srv/cartographer/plugins
openssl rand -hex 32 > "$CREDENTIALS_DIR/example-governance.token"
go run ./examples/plugin-hooks/service -listen 127.0.0.1:8090 \
  -token-file "$CREDENTIALS_DIR/example-governance.token" \
  -events "$HOME/example-governance/events.jsonl" -secrets "$HOME/example-governance/secrets.json"
```

Add `meridian.yaml` to the server config with the digest `plugin vendor` printed, restart Meridian, then reference a
secret from a Service page:

```yaml
secret_refs:
  - API_TOKEN=hook:example-governance/vault#prod/tickets/api
```

`secret_resolve` on that page asks the service for `prod/tickets/api`, and every audit entry, the `secret_resolve`
pair included (with `secret_resolver: example-governance/vault` in its completion), is appended to `events.jsonl` in
chain order. The service's tests (`go test ./examples/plugin-hooks/service`) run it against the server's own hook
client and check every answer against `docs/schemas/hooks/`.

## Rules the example follows

- **Audit.** The ack is the batch's `last_hash` and is sent only after the events are stored: a failed store answers
  `503` and the batch comes again. Delivery is at least once, so events are deduplicated by `id` (by `hash` for an entry
  without one). `gap: true` is logged: the store has a hole there. `fail_open` keeps Meridian serving while the store is
  down; `blocking: true` with `fail_closed` would refuse every call instead.
- **Secrets.** A resolver is `fail_closed`: a vault that does not answer is a `503`, never an empty value. An unknown
  key is a `deny` (its reason stays with the service: the caller reads only `refused by the resolver`). The value is never logged, only the reference's name.
- **Cache.** The service answers no `ttl_seconds`, so Meridian caches nothing and every resolution reaches
  `lookupSecret`. Add it once the vault call is in place, to save calls (`docs/hooks.md` §`secret_resolver`).
