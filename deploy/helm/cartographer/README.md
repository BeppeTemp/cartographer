# Cartographer Helm chart

Meridian, the Cartographer server, its embedded Atlas and Surveyors, one per perimeter: each is optional, but a
release holds at least one of Meridian and a Surveyor (`meridian.enabled: false` renders Surveyors only, against an
external Meridian at `meridian.url`; `atlas.enabled: false` turns the Atlas off). The chart is published with every release at the app's version:

```sh
helm install cartographer oci://ghcr.io/beppetemp/charts/cartographer --version <version> -f values.yaml
```

Installing from this directory defaults the image tag to the `v0.0.0-dev` placeholder, which does not
exist: set `meridian.image.tag` (and `surveyorImage.tag`). `values.yaml` is the reference for every key;
`helm show values` prints it. `helm template` prints the raw manifests for anyone who wants them.

## What it never does

- **One Meridian replica, always.** The per-KB lock is an in-process mutex and one process is the sole
  writer of a working copy. The Deployment has `replicas: 1` and the `Recreate` strategy, there is no
  replica, autoscaling or workload-kind value, and the values schema rejects such a key. Several Meridians
  are several releases.
- **No secret value, no `Secret` object.** Every secret is a reference to a Secret you create first.
- No Compass, no standalone Atlas, no ServiceAccount, RBAC or PodDisruptionBudget. A NetworkPolicy only when
  `networkPolicy.enabled` asks for it (§Hardening).

## Secrets to create

```sh
# Token source (a): the whole CARTOGRAPHER_TOKENS string (a bare token is an admin).
kubectl create secret generic cartographer-tokens --from-literal=tokens="$(openssl rand -hex 32)"
# The credentials directory: audit.key is required (the mount is read-only, Meridian cannot generate it).
kubectl create secret generic cartographer-credentials \
  --from-file=default.ssh=./id_ed25519 --from-file=known_hosts=./known_hosts \
  --from-literal=audit.key="$(openssl rand -hex 32)"
```

Back `audit.key` up: the audit log's signatures depend on it. A change in a Secret does not restart the
pod; restart it after rotating a token (`kubectl rollout restart`).

## Scenarios

Each has a values file in `ci/`, rendered and checked by `make helm-check` in the repository.

| Scenario | Values |
|---|---|
| Kubernetes minimal: tokens, one HTTPS KB, the default claim | `ci/meridian-minimal-values.yaml` |
| Kubernetes full: credentials, existing claim, Ingress with TLS, probe token | `ci/meridian-full-values.yaml` |
| Partitioned: one release per Meridian, each with its KBs | `ci/partitioned-a-values.yaml`, `ci/partitioned-b-values.yaml` |
| YAML tokens (source b) and the role a Surveyor token needs | `ci/meridian-yaml-tokens-values.yaml` |
| A token read from a file of the credentials Secret (`token_file`) | `ci/meridian-token-file-values.yaml` |
| Surveyor scheduled, as a CronJob | `ci/surveyor-scheduled-values.yaml` |
| Surveyor with an exec recipe, a derived image and a service account | `ci/surveyor-exec-values.yaml` |
| Surveyors only, against an external Meridian over HTTPS | `ci/surveyor-only-values.yaml` |
| Surveyors only, against a plain-HTTP Meridian (`allow_insecure_http` injected) | `ci/surveyor-only-http-values.yaml` |
| Kubernetes with native TLS: a `kubernetes.io/tls` Secret, a health port | `ci/meridian-tls-values.yaml` |
| Meridian without the Atlas | `ci/meridian-no-atlas-values.yaml` |
| Hardened: images by digest, NetworkPolicy with the Ingress controller allowed | `ci/meridian-hardened-values.yaml` |

## Meridian

**Config.** `meridian.config` is the Meridian YAML, rendered to the ConfigMap. The chart owns `http`, `data`
and `credentials_dir` (and `tls.enabled`, `tls.health_addr` with native TLS): setting one fails at template time. Keep `auth.mode` a quoted string. The file is
read once, so a change restarts the pod. The mount is read-only, so Meridian never rewrites it; a
removed key is ignored with a log line, and `helm upgrade` is the realignment. `kb clone` and `kb rename`
run inside the pod cannot persist into the ConfigMap: declare KBs in `meridian.config.kbs`.

A token can be read from a file instead of the config: put it as the key `<id>.auth-token` of the credentials Secret (the only extra mount the chart has) and write `token_file: /etc/cartographer-credentials/<id>.auth-token` with the `id` under `meridian.config.auth.tokens` (`ci/meridian-token-file-values.yaml`). Leave `meridian.tokens.existingSecret` unset: it sets `CARTOGRAPHER_TOKENS`, which replaces `auth.tokens` and with it every `token_file` entry. The base name must end `.auth-token` (inside the credentials directory a file named `default.token` would be read as a git credential). Rotating the Secret rotates the token within about 10 seconds plus the kubelet's sync delay, with no restart (`docs/deployment.md` §Credentials directory).

**Tokens**, exactly one source. (a) `meridian.tokens.existingSecret`: the key holds the whole
`CARTOGRAPHER_TOKENS` string, and `meridian.config.auth.tokens` must be empty, because the variable
replaces every YAML token. (b) `meridian.config.auth.tokens`, each `token` the whole-value reference
`${NAME}`, with `meridian.extraEnvFrom` naming the Secrets that hold `NAME` (an entry with `token_file:` instead needs no `extraEnvFrom`, and is exclusive with `token`). A literal token is refused: it
would be rendered into a ConfigMap. A Surveyor token needs source (b): it must declare `kind: surveyor`, and the flat `CARTOGRAPHER_TOKENS` string of `existingSecret` cannot carry a kind.

**Readiness.** The default is an `exec` that reads the body of `/health` (`"ready":true`), because
`/ready` needs a token when auth is on. To use `/ready`, set `meridian.probes.readiness.tokenSecret` to a
Secret key holding one of Meridian's own tokens with a read scope on one KB. Liveness and startup are
`httpGet /health` (HTTPS with native TLS); the startup allowance for the cold clone is five minutes. `terminationGracePeriodSeconds`
is 60: the shutdown takes up to 10 s of HTTP drain plus 10 s per KB, so raise it with the number of KBs.

**Native TLS.** `meridian.tls.secretName` names an existing `kubernetes.io/tls` Secret (keys `tls.crt` and
`tls.key`); empty keeps plain HTTP. The chart then projects both keys into `/etc/cartographer-credentials`
(next to the credentials Secret, whose other files stay visible) and sets `tls.enabled: true` and
`tls.health_addr` in the config; a volume, not a `subPath`, so a rotated certificate reaches the pod and the
server reloads it. The public port is TLS-only (TLS 1.3): liveness and startup are `httpGet` with
`scheme: HTTPS` (the kubelet does not verify the certificate), and the Service and the Surveyors injected by the
chart use `https://`, so the certificate must name the Service host and a private CA needs `ca_file` in the
Surveyor config. The kubelet probes the pod IP, which the loopback health listener does not serve, so the
readiness `exec` stays inside the pod and reads `http://127.0.0.1:<meridian.tls.healthPort>` (`/health` body or
`/ready` with the token), default 39274 (the public port plus one). `healthPort` must differ from 39273 and is
never exposed by the Service; `tls.enabled` and `tls.health_addr` are chart-owned in `meridian.config`
while the Secret is set, the other `tls` keys (`hsts_max_age`, `reload_interval`) pass through. The Ingress
`tls` block is the proxy's certificate and is independent: with native TLS the Ingress must speak HTTPS to the
Service (for ingress-nginx, `nginx.ingress.kubernetes.io/backend-protocol: HTTPS` in
`meridian.ingress.annotations`).

**Behind the Ingress.** Meridian's brake on failed authentications keys a request by its TCP peer, which behind the Ingress is the
ingress pod for every user. With `meridian.ingress.enabled` and `meridian.config.auth.rate_limit` unset the chart renders
`auth.rate_limit: off`: the brake is off. To turn it on put the ingress range in `meridian.config.auth.rate_limit.shared_addresses` (a list
of CIDRs; such a peer is never counted or locked, the chart refuses a scalar) or set `failures` and `window` knowingly. To write the key yourself, quote `"off"`: a bare `off` is a YAML boolean and the chart refuses it. `NOTES.txt` says the
brake is off, or warns when the mapping has no `shared_addresses`; `ci/meridian-ingress-ratelimit-values.yaml` is an example.

**Persistence.** By default a claim `<fullname>-data` that survives `helm uninstall`. Installing the
release again fails in Helm on ownership: set `meridian.persistence.existingClaim: <fullname>-data`.
`meridian.persistence.emptyDir: true` is an explicit opt-in that loses the audit log, the conflict
registries, `usage.json` and every clone at each restart. `meridian.credentials.enabled: false` mounts no
credentials Secret and Meridian keeps `audit.key` on the data volume.

## Hardening

- **Read-only root filesystem, always.** Meridian and every Surveyor run with `readOnlyRootFilesystem: true`,
  no privilege escalation, every capability dropped and the `RuntimeDefault` seccomp profile. Meridian writes
  only to `/data` (the update check's cache included); git and `sops` (each call gets a fresh `HOME` under the
  temp directory) write their temporary files to an `emptyDir` on `/tmp`. Overriding `meridian.securityContext` keeps the keys
  you do not set (Helm merges maps); setting `readOnlyRootFilesystem: false` is the only way back.
- **Images by digest.** `meridian.image.digest` and `surveyorImage.digest` (`sha256:<64 hex>`) pull
  `<repository>@<digest>` and ignore the tag, so the image cannot change under a moved tag. The digest of each
  image is attested at release (`deployment.md` §Verifying a release). `surveyorImage.digest` pins the default
  Surveyor image only: an entry whose `image` sets its own repository or tag uses its own `image.digest`, or none.
- **NetworkPolicy.** `networkPolicy.enabled: true` renders two policies, for a cluster whose network plugin
  enforces them: Meridian's port 39273 is reachable only from the release's own Surveyors and from the peers in
  `networkPolicy.ingressFrom` (add the Ingress controller's namespace, and the namespaces of in-cluster clients),
  and nothing reaches a Surveyor pod, which serves no port. Egress is not restricted: git remotes, hook
  endpoints and model endpoints differ per install, so an egress policy is yours to add.

## Surveyors

`surveyors` is a list, one entry per perimeter: `name`, `mode` (`deployment` or `cronjob` with a
`schedule`, run with `--once`), `config` (the Surveyor YAML, no secret in it), `existingSecret` (every
key of that Secret becomes an environment variable) and the optional keys documented in `values.yaml`.
`files` adds text files next to the config, which `instructions_file` names by plain name. An entry has no
port, probe or persistent volume: its ConfigMap and one `emptyDir` on `/tmp`.

- Without a `server_url` the chart injects the Meridian URL and, for an `http` one, `allow_insecure_http: true`,
  so the token crosses the network in clear (the install notes say so): the in-cluster Service URL when
  `meridian.enabled` is true, `meridian.url` when it is false (a Surveyors-only release has no Service to
  point at). To avoid it, set `server_url` to the Ingress's HTTPS URL, or `meridian.url` to an HTTPS one.
- `image` overrides the Surveyor image with a derived one (an exec recipe's tools); it must keep the
  entrypoint `cartographer surveyor`, because the chart passes only arguments.
- `serviceAccountName` also mounts the API token on that entry's pod, for a system source. The account
  and its read-only role are yours.
- A CronJob tick outside the config's window or idle trigger runs nothing and exits 0: the schedule only
  decides when the process starts.

## Upgrade and uninstall

The image tag is the chart's `appVersion`, so an upgrade is a new chart version:
`helm upgrade <release> oci://ghcr.io/beppetemp/charts/cartographer --version <version>`. Under a GitOps
controller the version is merged and applied later: read the Deployment's image back before trusting
`kubectl rollout status`. `helm uninstall` keeps the data claim.
