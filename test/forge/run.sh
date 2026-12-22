#!/usr/bin/env bash
# The sync scenarios against a real forge (D996): Forgejo or GitLab CE in a
# container, the token over HTTPS, a header-bearing write, a header-less one
# (refused with no identity, committed as the server file's with one),
# sync_pull from a second clone, a protected branch, and (Forgejo) SSH.
#
#   test/forge/run.sh forgejo|gitlab       needs docker, curl, python3, git, make
#
# Not part of `make gate`, `make e2e` or an ordinary PR: CI runs it on the
# release PR, on a PR that touches test/forge/ and on workflow_dispatch (job
# `forge`); by hand, run it from the repository root. FORGE_KEEP=1 leaves the
# container up. Pinned images (forgejo by its major tag from its own registry, gitlab by full version), never
# `latest`; bump them here. Forgejo's key call (POST /user/keys) needs basic auth
# since 15.0.14, the token is refused there.
set -euo pipefail

FORGE=${1:-}
FORGEJO_IMAGE=${FORGEJO_IMAGE:-data.forgejo.org/forgejo/forgejo:15}
GITLAB_IMAGE=${GITLAB_IMAGE:-gitlab/gitlab-ce:18.11.12-ce.0}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BIN="$ROOT/bin/cartographer"
[ -x "$BIN" ] || make -C "$ROOT" build
WORK="$(mktemp -d "${TMPDIR:-/tmp}/cartographer_forge_XXXXXX")"
CONTAINER="cartographer-forge-$FORGE-$$"
PORT=${FORGE_PORT:-18930}        # the forge's HTTP port on 127.0.0.1
SSH_PORT=${FORGE_SSH_PORT:-18931} # Forgejo's SSH port
SRV_PORT=${FORGE_SERVER_PORT:-18932}
SRV_PID=""
FAILURES=0

# No git identity on this host, as in test/e2e/run.sh: what the server commits
# as must come from the server, never from the runner's config.
export GIT_CONFIG_GLOBAL="$WORK/gitconfig" GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
# useConfigOnly: git must not guess an identity from the passwd entry and hostname.
printf '[init]\n\tdefaultBranch = main\n[user]\n\tuseConfigOnly = true\n' > "$GIT_CONFIG_GLOBAL"
unset GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL EMAIL
if git var GIT_COMMITTER_IDENT >/dev/null 2>&1; then
    echo "[ERROR] the isolated git config still yields an identity: the isolation regressed" >&2
    exit 1
fi

pass() { echo "[PASS] $1"; }
fail() { echo "[FAIL] $1"; FAILURES=$((FAILURES + 1)); }
check() { # check DESCRIPTION CONDITION-COMMAND...
  local d=$1; shift
  if "$@"; then pass "$d"; else fail "$d"; fi
}

cleanup() {
  [ -n "$SRV_PID" ] && kill "$SRV_PID" 2>/dev/null && wait "$SRV_PID" 2>/dev/null || true
  if [ "$FAILURES" -gt 0 ] || [ -n "${FORGE_LOGS:-}" ]; then
    docker logs --tail 80 "$CONTAINER" 2>&1 | sed 's/^/[forge] /' || true
  fi
  [ -n "${FORGE_KEEP:-}" ] && { echo "[forge] container $CONTAINER kept; work dir $WORK"; return; }
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

case "$FORGE" in
  forgejo|gitlab) ;;
  *) echo "usage: $0 forgejo|gitlab" >&2; exit 2 ;;
esac
for tool in docker curl python3 git; do
  command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 2; }
done

BASE="http://127.0.0.1:$PORT"
USERNAME=ada
EMAIL=ada@example.test
PASSWORD='Passw0rd-for-tests-only'
ADA='Ada Example <ada@example.test>'

json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }

wait_for() { # wait_for DESCRIPTION SECONDS COMMAND...
  local what=$1 limit=$2; shift 2
  local t=0
  until "$@" >/dev/null 2>&1; do
    t=$((t + 3)); sleep 3
    [ "$t" -lt "$limit" ] || { echo "[ERROR] timed out waiting for $what" >&2; docker logs --tail 40 "$CONTAINER" >&2 || true; exit 1; }
  done
  echo "[forge] $what ready after ~${t}s"
}

# --- the forge: container, user, access token, empty project ---------------
start_forgejo() {
  docker run -d --name "$CONTAINER" -p "127.0.0.1:$PORT:3000" -p "127.0.0.1:$SSH_PORT:22" \
    -e FORGEJO__security__INSTALL_LOCK=true \
    -e FORGEJO__server__ROOT_URL="$BASE/" \
    -e FORGEJO__server__DOMAIN=127.0.0.1 \
    -e FORGEJO__server__SSH_DOMAIN=127.0.0.1 \
    -e FORGEJO__server__SSH_PORT="$SSH_PORT" \
    -e FORGEJO__database__DB_TYPE=sqlite3 \
    -e FORGEJO__service__DISABLE_REGISTRATION=true \
    -e FORGEJO__log__LEVEL=Warn \
    "$FORGEJO_IMAGE" >/dev/null
  wait_for "Forgejo" 300 curl -sf "$BASE/api/healthz"
  # The first account cannot come from the API (registration is closed and an
  # empty instance has no admin): the one place the CLI is used.
  docker exec -u 1000 "$CONTAINER" forgejo admin user create --admin --username "$USERNAME" \
    --password "$PASSWORD" --email "$EMAIL" --must-change-password=false >/dev/null
  TOKEN=$(curl -sf -u "$USERNAME:$PASSWORD" -X POST "$BASE/api/v1/users/$USERNAME/tokens" \
    -H 'content-type: application/json' -d '{"name":"ci","scopes":["all"]}' | json 'd["sha1"]')
  curl -sf -X POST "$BASE/api/v1/user/repos" -H "Authorization: token $TOKEN" -H 'content-type: application/json' \
    -d '{"name":"kb-rules","private":true,"auto_init":false,"default_branch":"main"}' >/dev/null
  REMOTE="$BASE/$USERNAME/kb-rules.git"
  api() { # api METHOD PATH [JSON]
    curl -s -X "$1" "$BASE/api/v1$2" -H "Authorization: token $TOKEN" -H 'content-type: application/json' ${3:+-d "$3"}
  }
  # remote_commit_field FIELD -> the newest commit on main, author|committer email
  remote_commit() {
    api GET "/repos/$USERNAME/${1:-kb-rules}/commits?sha=main&limit=1&stat=false&verification=false&files=false" \
      | json "d[0]['commit']['author']['email'] + ' ' + d[0]['commit']['committer']['email'] + ' ' + d[0]['sha']"
  }
  protect_main() {
    api POST "/repos/$USERNAME/kb-rules/branch_protections" \
      '{"branch_name":"main","rule_name":"main","enable_push":false,"enable_push_whitelist":false,"apply_to_admins":true}' >/dev/null
  }
  # POST /user/keys needs basic auth since Forgejo 15.0.14: the token is refused.
  add_ssh_key() {
    curl -sf -u "$USERNAME:$PASSWORD" -X POST "$BASE/api/v1/user/keys" -H 'content-type: application/json' \
      -d "{\"title\":\"ci\",\"key\":\"$(cat "$1")\"}" >/dev/null \
      || { echo "[ERROR] POST /user/keys (basic auth) was refused by the forge: the SSH key is not registered" >&2; exit 1; }
  }
  SSH_REMOTE="ssh://git@127.0.0.1:$SSH_PORT/$USERNAME/kb-rules.git"
}

start_gitlab() {
  docker run -d --name "$CONTAINER" --shm-size 256m -p "127.0.0.1:$PORT:$PORT" \
    -e GITLAB_ROOT_PASSWORD="$PASSWORD" \
    -e GITLAB_OMNIBUS_CONFIG="external_url '$BASE'; nginx['listen_port']=$PORT; nginx['listen_https']=false; puma['worker_processes']=0; sidekiq['concurrency']=4; prometheus_monitoring['enable']=false; gitlab_rails['gitlab_signup_enabled']=false" \
    "$GITLAB_IMAGE" >/dev/null
  # Booting takes minutes. /-/readiness is 404 for a client outside the
  # instance's monitoring allowlist (the docker bridge is), so the sign-in page
  # answering 200 is the sign that Rails serves.
  wait_for "GitLab CE" 900 curl -sf -o /dev/null "$BASE/users/sign_in"
  # A personal access token with a known value, made in the instance itself:
  # the API cannot mint the first one.
  TOKEN="glpat-ci$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
  docker exec "$CONTAINER" gitlab-rails runner "
    u = User.find_by_username('root'); u.update!(email: '$EMAIL', skip_reconfirmation: true) rescue nil
    t = u.personal_access_tokens.create!(name: 'ci', scopes: [:api, :write_repository, :read_repository], expires_at: 30.days.from_now)
    t.set_token('$TOKEN'); t.save!" >/dev/null
  USERNAME=root
  api() {
    curl -s -X "$1" "$BASE/api/v4$2" -H "PRIVATE-TOKEN: $TOKEN" -H 'content-type: application/json' ${3:+-d "$3"}
  }
  PID=$(api POST /projects '{"name":"kb-rules","visibility":"private","initialize_with_readme":false,"default_branch":"main"}' | json 'd["id"]')
  REMOTE="$BASE/root/kb-rules.git"
  remote_commit() {
    api GET "/projects/$PID/repository/commits?ref_name=main&per_page=1" \
      | json "d[0]['author_email'] + ' ' + d[0]['committer_email'] + ' ' + d[0]['id']"
  }
  protect_main() { # nobody pushes to main
    api DELETE "/projects/$PID/protected_branches/main" >/dev/null
    api POST "/projects/$PID/protected_branches?name=main&push_access_level=0&merge_access_level=40" >/dev/null
    # GitLab applies the rule after the API answers: a write right after can
    # still go through. Wait, bounded, until the API reports nobody may push...
    wait_for "the protection of main" 60 main_is_locked
    # ...and then until the push path refuses a write: it reads a cached view
    # that lags the API by a moment (a write 0.2 s after the API wait went through).
    local prev; prev=$(remote_head)
    wait_for "the push path refusing main" 120 main_push_refused "$prev"
    [ "$(remote_head)" = "$prev" ] || { echo "[ERROR] a probe push moved main off $prev" >&2; exit 1; }
  }
  remote_head() { # the sha of main on the forge
    api GET "/projects/$PID/repository/commits?ref_name=main&per_page=1" | json "d[0]['id']"
  }
  # main_push_refused PREV: push a throwaway commit to main with the token; 0 when
  # the forge refuses it. A probe the forge accepted is undone at once (main is
  # forced back to PREV, the rule not biting yet) and the probe counts as not refused.
  main_push_refused() {
    local prev=$1 probe="$WORK/probe" out
    [ -d "$probe/.git" ] || git -c credential.helper="!f() { echo username=token; echo password=$TOKEN; }; f" \
      clone -q "$REMOTE" "$probe" || return 1
    local g=(git -C "$probe" -c "credential.helper=!f() { echo username=token; echo password=$TOKEN; }; f"
      -c user.name=Probe -c user.email=probe@example.test)
    "${g[@]}" reset -q --hard "$prev" || return 1
    "${g[@]}" commit -q --allow-empty -m "probe: refused when main is protected" || return 1
    if out=$("${g[@]}" push origin HEAD:main 2>&1); then
      "${g[@]}" push -q --force origin "$prev:main" >/dev/null 2>&1 || true
      return 1
    fi
    # only a refusal by the forge counts, not a network or auth failure
    grep -q 'remote rejected' <<<"$out"
  }
  main_is_locked() { # wait_for ignores the status of a failed read
    [ "$(api GET "/projects/$PID/protected_branches/main" | json "d['push_access_levels'][0]['access_level']")" = 0 ]
  }
  SSH_REMOTE=""
  # The membership rule is a push rule, a Premium feature: CE answers 404/403.
  RULE=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/v4/projects/$PID/push_rule" \
    -H "PRIVATE-TOKEN: $TOKEN" -d 'member_check=true' || true)
  if [ "$RULE" = 200 ] || [ "$RULE" = 201 ]; then MEMBER_RULE=1; else
    MEMBER_RULE=""; echo "[forge] push rules are not in this GitLab edition (HTTP $RULE): the member check is covered by test/forge/pre-receive.sh in the Go tests and scenario 21"
  fi
}

MEMBER_RULE=${MEMBER_RULE:-}
"start_$FORGE"
echo "[forge] $FORGE up, project $REMOTE"

# --- the server on a KB created against that remote ---------------------------
CRED="$WORK/credentials"; DATA="$WORK/data"
mkdir -p "$CRED" "$DATA"
printf '%s' "$TOKEN" > "$CRED/kb-rules.token"; chmod 600 "$CRED/kb-rules.token"
export CARTOGRAPHER_CREDENTIALS_DIR="$CRED" CARTOGRAPHER_AUDIT_LOG="$WORK/audit/audit.log"
# `kb create --remote` pushes with the operator's own git credentials: it does not
# read the credentials directory, which the server does. A helper stands for them.
operator_git() {
  GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=credential.helper \
    GIT_CONFIG_VALUE_0="!f() { echo username=token; echo password=$TOKEN; }; f" "$@"
}
operator_git "$BIN" kb create kb-rules --remote "$REMOTE" --data "$DATA" --local >"$WORK/kb-create.log" 2>&1 \
  || { cat "$WORK/kb-create.log"; fail "kb create against the forge over HTTPS"; exit 1; }
pass "kb create against the forge over HTTPS"
KB="$DATA/kb-rules"

MCP="http://127.0.0.1:$SRV_PORT/mcp?kb=kb-rules"
# A local server (auth off) commits as the git identity of its user and refuses a
# write to a KB with a remote when it has none (D1974). The host has none (lines
# 30-38); the server file below, started later, gives it the one the forge sees.
SERVER_IDENT='Server User <server@example.test>'
SERVER_EMAIL=server@example.test
SERVER_FILE="$WORK/server.yaml"
printf 'git:\n  identities:\n    default: "%s"\n' "$SERVER_IDENT" > "$SERVER_FILE"
SERVE_ARGS=()   # the server file is added once a scenario needs the identity
start_server() { # start_server LOGFILE
  K_SERVICE=forge CARTOGRAPHER_AUTH=false "$BIN" serve --data "$DATA" --http "127.0.0.1:$SRV_PORT" \
    ${SERVE_ARGS[@]+"${SERVE_ARGS[@]}"} >"$WORK/$1" 2>&1 &
  SRV_PID=$!
  wait_for "the server" 60 bash -c "curl -sf http://127.0.0.1:$SRV_PORT/health | grep -q '\"started_at\"' && ! curl -sf http://127.0.0.1:$SRV_PORT/health | grep -q bootstrapping"
}
stop_server() { kill "$SRV_PID"; wait "$SRV_PID" 2>/dev/null || true; }
start_server serve.log

call() { # call TOOL ARGS [AUTHOR] -> the raw JSON-RPC response
  local h=(); [ -n "${3:-}" ] && h=(-H "Cartographer-Author: $3")
  curl -s -X POST "$MCP" ${h[@]+"${h[@]}"} -H 'content-type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$1\",\"arguments\":$2}}"
}
page() { # page NAME BODY [AUTHOR]: an Index page and the note it links (write gate, D907)
  call concept_batch "{\"operations\":[{\"op\":\"write\",\"id\":\"rules/$1\",\"index_entry\":true,\"frontmatter\":{\"type\":\"Index\",\"title\":\"$1\"},\"body\":\"# $1\\n\\nSee [[rules/$1/note]].\\n\"},{\"op\":\"expand\",\"id\":\"rules/$1\"},{\"op\":\"write\",\"id\":\"rules/$1/note\",\"index_entry\":true,\"frontmatter\":{\"type\":\"note\",\"title\":\"$1 note\"},\"body\":\"$2\"}]}" "${3:-}"
}
contains() { grep -q "$2" <<<"$1"; }
head_is() { [ "$(remote_commit)" = "$1" ]; }
no_warning() { ! grep -q sync_state <<<"$1"; }

call map_create '{"name":"rules","title":"Rules"}' "$ADA" >/dev/null

echo "--- a write that names its author ---"
OUT=$(page one "By a header." "$ADA")
check "the push lands (no sync warning)" no_warning "$OUT"
read -r AE CE SHA_A <<<"$(remote_commit)"
check "the forge shows the header's author and committer" [ "$AE $CE" = "$EMAIL $EMAIL" ]

echo "--- a write with no header, no identity anywhere ---"
BEFORE=$(remote_commit)
OUT=$(page none "By nobody.")
check "the write is refused with the missing-identity text" contains "$OUT" "no git identity for this KB"
check "the forge head is unchanged" head_is "$BEFORE"

echo "--- a write with no header, the server file names an identity ---"
stop_server
SERVE_ARGS=(--config "$SERVER_FILE")
start_server serve1b.log
OUT=$(page two "By the server identity.")
if [ -n "$MEMBER_RULE" ]; then
  check "the member rule refuses the server identity" contains "$OUT" sync_state
else
  check "the push lands (no sync warning)" no_warning "$OUT"
  read -r AE CE SHA_B <<<"$(remote_commit)"
  check "the forge shows the configured server identity" [ "$AE" = "$SERVER_EMAIL" ] \
    && check "the server identity is not Ada's" [ "$AE" != "$EMAIL" ]
fi

echo "--- a second clone publishes; the next write pulls it in ---"
SECOND="$WORK/second"
operator_git git clone -q "$REMOTE" "$SECOND"
(
  cd "$SECOND"
  mkdir -p data/rules && printf 'From a second clone.\n' > data/rules/second.md
  git add -A && git -c user.name="Bo Example" -c user.email=bo@example.test commit -q -m "second clone"
  operator_git git push -q origin HEAD:main
) || fail "the second clone could not push"
# (sync_pull is the provisioning manifest tool: the git pull is the sync-in that
# precedes every write.)
OUT=$(page four "After the second clone." "$ADA")
check "the write after the pull lands" no_warning "$OUT"
check "the second clone's file was pulled in" [ -f "$KB/data/rules/second.md" ]
read -r AE CE SHA_D <<<"$(remote_commit)"
check "the forge's head is the new write, on top of the second clone's" [ "$AE $CE" = "$EMAIL $EMAIL" ]

echo "--- a protected branch ---"
BEFORE=$(remote_commit)
protect_main
OUT=$(page three "Behind a protected branch." "$ADA")
check "the write reports the protected branch" contains "$OUT" protected
check "the remote did not move" head_is "$BEFORE"
check "the change is kept in the clone" [ -f "$KB/data/rules/three/note.md" ]

if [ -n "$SSH_REMOTE" ]; then
  echo "--- SSH (Forgejo): the KB's own key, <kb>.ssh ---"
  ssh-keygen -q -t ed25519 -N '' -f "$WORK/id" -C ci
  add_ssh_key "$WORK/id.pub"
  ssh-keyscan -t ed25519 -p "$SSH_PORT" 127.0.0.1 > "$CRED/known_hosts" 2>/dev/null
  cp "$WORK/id" "$CRED/kb-ssh.ssh"; chmod 600 "$CRED/kb-ssh.ssh"
  api POST /user/repos '{"name":"kb-ssh","private":true,"auto_init":false,"default_branch":"main"}' >/dev/null
  # kb create pushes with the operator's ssh, as with the token above.
  if GIT_SSH_COMMAND="ssh -i '$CRED/kb-ssh.ssh' -o UserKnownHostsFile='$CRED/known_hosts' -o StrictHostKeyChecking=yes" \
      "$BIN" kb create kb-ssh --remote "ssh://git@127.0.0.1:$SSH_PORT/$USERNAME/kb-ssh.git" --data "$DATA" --local >"$WORK/kb-ssh.log" 2>&1; then
    pass "kb create against the forge over SSH"
  else
    cat "$WORK/kb-ssh.log"; fail "kb create against the forge over SSH"
  fi
  # The server mounts it at its next start, and writes with <kb>.ssh alone.
  stop_server
  start_server serve2.log
  MCP="http://127.0.0.1:$SRV_PORT/mcp?kb=kb-ssh"
  call map_create '{"name":"rules","title":"Rules"}' "$ADA" >/dev/null
  OUT=$(page one "Over SSH." "$ADA")
  read -r AE CE SHA_S <<<"$(remote_commit kb-ssh)"
  check "a write over SSH lands" no_warning "$OUT"
  check "the forge's head is the clone's head after the write over SSH" \
    [ "$SHA_S" = "$(git -C "$DATA/kb-ssh" rev-parse HEAD)" ]
  check "the forge shows the header's author over SSH" [ "$AE $CE" = "$EMAIL $EMAIL" ]
fi

echo
if [ "$FAILURES" -eq 0 ]; then echo "[forge $FORGE] PASS"; else echo "[forge $FORGE] FAIL ($FAILURES)"; exit 1; fi
