# Encrypted values: the SOPS flow, end to end

## 0. Do you need this at all?

A KB that holds no service credentials needs **none** of this. Skip the whole
reference and come back when a concept needs to reference a real secret.

You need it when the KB describes a service whose credentials an agent should be
able to resolve — a client secret, an API token, a database password — and you
want that value versioned with the KB rather than pasted into a chat.

## 1. The boundary: what you do, what Cartographer does

This is the part that traps people, so it comes before the procedure.

| Step | Who |
|---|---|
| Generate the age key | **you**, with `age-keygen` |
| Write the root `.sops.yaml` creation rules | **you**, with `cartographer kb secrets init <kb> --recipient <age-pub> [--key-file <path>]` (the admin-only `secrets_init` tool writes and commits it, and the command installs the key); or by hand, as below |
| Create the **first** encrypted file and choose its recipients | **you**, with the `sops` CLI |
| Rotate or add a pointer in an encrypted file, or create a new file the creation rules already cover | Cartographer (`secret_set`) |
| Declare which values a concept uses | Cartographer (`concept_write`, `secret_refs`) |
| Resolve declared values | Cartographer (`secret_resolve`, `service_get`) |

`secret_set`, `secret_resolve` and `service_get` are in `tools/list`; `secret_set` and `secret_resolve` need an unscoped `rw` rule on the whole KB that allows secrets (on a `kind: client` token it says `secrets: allow`), and so does writing `secret_refs` or `secrets_source` (a token whose write rules are all scoped, or do not allow secrets, is refused with `secrets_restricted`).

An MCP descriptor (`mcp/<slug>.json`) takes a secret in `env` or `headers` as `${secret:<concept-id>#NAME}`
(`NAME` a `secret_refs` name of that concept; `env_literal` is for non-secret constants). Clients are given
`cartographer mcp exec <kb>/<slug>`, which resolves it at each start (needs `rw`); the value is never written to a client file.

`secret_set` refuses any path that is not a local `secrets/*.sops.yaml`. It creates a
file that does not exist only when the root `.sops.yaml` has a creation rule matching
the path and the server's age key is one of that rule's recipients; the recipients are
the rule's, never yours. With no `.sops.yaml`, no matching rule or a key that is not a
recipient it refuses with the reason: that is the operator's step (§2). The server
commits the new file through its normal write flow: do not run `git` in the KB clone.
A new file starts as mappings, so the key is a pointer of keys, not a list index.

## 2. Operator-only steps

### 2.1 Generate an age key

```bash
age-keygen -o <credentials_dir>/<kb-name>.age
```

`age-keygen` 1.4 or later makes a post-quantum key (recipient `age1pq1…`, about 1960
characters) by default; `kb secrets init` accepts it, but the `sops` the server runs must
support it: sops 3.13.3 or later is known to work (the server needs sops 3.11.0 or later
at all). On an older `sops`, generate a classic key
with `age-keygen -pq=false -o <credentials_dir>/<kb-name>.age`.

`<credentials_dir>` is the server's credentials directory (`credentials_dir`,
default `<data>/credentials`, e.g. `~/cartographer-data/credentials` for a local
service); on Kubernetes the key goes into the Secret mounted there instead. Keep
it **outside the KB**. It is passed to the `sops` child process as
`SOPS_AGE_KEY_FILE` and must never be committed. The server reads
`<kb-name>.age`, else `default.age`, the key of every KB without its own.

This file is the **only** key the server's `sops` can use: it runs
`sops` with an isolated environment and an empty home, so a `SOPS_AGE_KEY`
exported in your shell, `~/.config/sops/age/keys.txt` or an SSH key under
`~/.ssh` is ignored. `sops` working in your terminal does not prove the server
can decrypt — this key must be a recipient of the file.

### 2.2 Write the root `.sops.yaml`

On the server machine, `cartographer kb secrets init <kb> --recipient <age-pub> --key-file <path>` writes the rule below through the server, commits it and installs the key as `<kb>.age`; no restart is needed. The manual steps stay as the fallback (a remote server, no admin token).

At the **root of the KB repository**, not inside `secrets/`:

```yaml
creation_rules:
  - path_regex: secrets/.*\.sops\.yaml$
    age: age1qqqq...   # the public key printed by age-keygen
```

Test the regex before relying on it — a rule that does not match means `sops`
writes the file in **plaintext** and you will not be told:

```bash
sops --verbose encrypt --in-place secrets/probe.sops.yaml
```

### 2.3 Create the first encrypted file

```bash
mkdir -p secrets
sops secrets/keycloak.sops.yaml    # opens $EDITOR on a new encrypted file
```

Write plain YAML in the editor; `sops` encrypts the values on save. Confirm the
result really is encrypted before committing:

```bash
grep -q 'ENC\[' secrets/keycloak.sops.yaml && echo encrypted
```

Commit and push it like any other KB file.

## 3. Cartographer-side steps

### 3.1 The Service concept

Service descriptors are ordinary concepts under `services/` with `type: Service`.
**`Service` is a reserved type**, matched case-insensitively (D158), so
`type: service` works too. Keep the frontmatter **flat** — Cartographer's
scalar/list subset is what `service_get` reads:

```yaml
---
type: Service
title: Keycloak
kind: idp
base_url: https://keycloak.example.internal
secret_refs:
  - CLIENT_SECRET=secrets/keycloak.sops.yaml#/work_client/DEV/client_secret
  - ADMIN_PASSWORD=secrets/keycloak.sops.yaml#/admin/0/password
---
```

Each `secret_refs` entry is exactly `NAME=secrets/file.sops.yaml#/json-pointer`.
Resolution returns only the declared `NAME` values — that is the least-privilege
form, and it is the one to use. The older `secrets_source: secrets/file.sops.yaml`
declares the *whole file* and is kept only for descriptors that already use it.

### 3.2 Resolve

```
service_get(service_id: "services/keycloak", resolve_secrets: true)
service_get(service_id: "services/keycloak", resolve_secrets: true, reveal: true)
secret_resolve(concept_id: "services/keycloak")
secret_resolve(concept_id: "services/keycloak", names: ["CLIENT_SECRET"], reveal: true)
```

`secret_resolve` works on **any** concept, not only a Service: a task or dossier
page can own its own `secret_refs`.

`service_get(resolve_secrets: true)` and `secret_resolve` both **redact by
default**: you get the sorted key names with `<redacted>` values, which is what
verifying that resolution works actually needs. Pass `reveal: true` only when
the value itself is needed: it returns the values and is **recorded in the audit
trail** — printing a credential is a decision, and the transcript keeps it.
`secret_resolve`'s `names` filters the keys and composes with redaction, so you
can confirm *which* of several keys resolve without printing any of them.

A decrypted value must never be written back into a concept body.

### 3.3 Rotate

```
secret_set(path: "secrets/keycloak.sops.yaml", key: "/work_client/DEV/client_secret", value: "<new>")
```

It runs `sops set --value-stdin`, verifies the result is still encrypted, and
commits through the normal KB write flow. Requires an unscoped `rw` rule that allows
secrets (on a `kind: client` token, `secrets: allow`; see above) and the KB's age key in the server's credentials directory.

## 4. JSON Pointer rules

Cartographer flattens the decrypted YAML's scalar leaves into RFC 6901 JSON
Pointers. Given:

```yaml
work_client:
  DEV:
    client_secret: s3cr3t
admin:
  - client_secret: other
```

the pointers are `/work_client/DEV/client_secret` and `/admin/0/client_secret` —
a list index is a path segment. In a mapping key, `~` is escaped as `~0` and `/`
as `~1`. A null leaf is the empty string.

## 5. Failure modes, by the symptom you will actually see

| Symptom | Cause and fix |
|---|---|
| `sops` not found | The `sops` CLI is not in the server's `PATH`. Resolution shells out to it; install it on the machine or image running the server. |
| resolution fails to decrypt | The configured age key is not a recipient of that file, or no key is configured (an exported `SOPS_AGE_KEY` or default `keys.txt` is ignored — §2.1). Re-encrypt with `sops updatekeys`, or point at the right key (§2.1 order). |
| resolution refused over HTTP | `service_get(resolve_secrets)` and `secret_set` need **`rw`** scope. A `kb:<name>:r` token cannot resolve. |
| `lint` reports `secrets_on_non_service` | `secret_refs` or `secrets_source` was declared on a concept whose `type` is not `Service`. This is the most common mistake; fix the type or move the refs. |
| a `NAME` resolves to nothing | The JSON Pointer does not exist in the decrypted file. Check it with `sops decrypt secrets/<file>.sops.yaml` and re-read §4. |
| `secret_set: file does not exist and the KB has no .sops.yaml` | Encryption is not set up for this KB. Go back to §2.2 and §2.3. |
| `secret_set: no .sops.yaml creation rule matches` or `not a recipient` | The rule does not cover the path, or the server's key is not one of its recipients: fix the rule (§2.2) or the key (§2.1). `kb_status` `capabilities.secrets.hint` names the recipient the KB expects. |
| `capabilities.secrets: missing key` | Read the `hint`. The age key is read from `credentials_dir` on each use: a key file added later (`cartographer kb secrets init … --key-file`) is picked up without a restart. |
| the committed file is readable plaintext | The `.sops.yaml` `path_regex` did not match. Fix the rule (§2.2), re-encrypt, and treat the plaintext value as **compromised** — git history is forever: rotate it upstream. |

## 6. Hygiene

- **Multiple recipients** whenever losing one key must not make recovery
  impossible.
- **On offboarding**, update recipients *and* rotate the real upstream
  credentials: encrypted historical values remain in git forever.
- Keep at least one **tested** offline recovery key. Untested is unrecovered.
- SOPS is **encrypted storage, not a dynamic secret manager**: it issues no
  short-lived credentials and rotates no service on its own.

Full reference: <https://github.com/BeppeTemp/cartographer/blob/main/docs/skills-services-secrets.md>.
