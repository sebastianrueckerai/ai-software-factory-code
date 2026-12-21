#!/bin/sh
# The read gate's program: kubectl proxy, which refuses every write, git
# daemon, which refuses every push, the loop that keeps the served copies
# current, and pgbouncer and caddy when the pod asks for them, each started
# once its key is there and ended, so the pod starts again, when the key's
# content changes. It ends when one of them ends, so the pod starts again.
set -eu

# the seams of the test: nothing sets them in production
git_dir=${GATE_GIT_DIR:-/srv/git}
keys=${GATE_KEYS:-/keys}
known_hosts=${GATE_KNOWN_HOSTS:-/known_hosts/known_hosts}
caddyfile=${GATE_CADDYFILE:-/etc/caddy/Caddyfile}
key_wait=${GATE_KEY_WAIT:-10}
key_check=${GATE_KEY_CHECK:-60}

log() { printf 'gate: %s\n' "$*" >&2; }

# run <name> <program>...: the program in the background. Its end ends the gate.
run() {
  name=$1
  shift
  log "$name starts"
  (
    code=0
    ("$@") || code=$?
    log "$name ended with code $code: the pod starts again"
    kill -USR1 "$$" 2>/dev/null
  ) &
}

# fetch copies each repository behind its deploy key, then every 60 seconds.
fetch() {
  while :; do
    for repo in $GATE_REPOS; do
      dir=$git_dir/$repo.git
      key=$keys/${repo%/*}_${repo#*/}
      if [ ! -s "$key" ]; then
        log "$repo: $key is missing or empty, not fetched"
        continue
      fi
      ssh="ssh -i $key -o IdentitiesOnly=yes -o UserKnownHostsFile=$known_hosts -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=10"
      if [ -d "$dir" ]; then
        GIT_SSH_COMMAND=$ssh git -C "$dir" fetch --prune
      else
        rm -rf "$dir.tmp" &&
          mkdir -p "${dir%/*}" &&
          GIT_SSH_COMMAND=$ssh git clone --quiet --mirror "ssh://git@${FORGEJO_SSH}/$repo.git" "$dir.tmp" &&
          mv "$dir.tmp" "$dir" &&
          log "$repo: cloned"
      fi || log "$repo: fetch failed, the next try is in 60 s"
    done
    sleep 60
  done
}

# the pod stops on TERM, a program that ends stops the pod
trap 'exit 0' TERM INT
trap 'exit 1' USR1

mkdir -p "$git_dir"
run "kubectl proxy" kubectl proxy --port=8001 --address=0.0.0.0 --accept-hosts='.*' --reject-methods='^POST|^PUT|^PATCH|^DELETE' -v=6
run "git daemon" git daemon --base-path="$git_dir" --export-all --verbose --listen=0.0.0.0 --port=9418 --informative-errors
run "the fetch loop" fetch

# when_keyed <name> <function>: in the background, waits for the key file
# keys/<name>, calls the function with its content, and ends the gate when
# the file's content later differs from the one the program started with.
when_keyed() {
  keyfile=$keys/$1
  start=$2
  (
    [ -s "$keyfile" ] || log "$keyfile is missing or empty: $1 waits for it"
    until [ -s "$keyfile" ]; do sleep "$key_wait"; done
    started=$(cat "$keyfile")
    "$start" "$started"
    while sleep "$key_check"; do
      if [ "$(cat "$keyfile" 2>/dev/null)" != "$started" ]; then
        log "$keyfile changed: the pod starts again"
        kill -USR1 "$$" 2>/dev/null
        exit 0
      fi
    done
  ) &
}

start_pgbouncer() {
  (
    umask 077
    rm -f /etc/pgbouncer/pgbouncer.ini
    printf '[databases]\ngateway = host=%s port=5432 user=factory_reader password=%s\n\n[pgbouncer]\nlisten_addr = 0.0.0.0\nlisten_port = 6432\nauth_type = any\n' \
      "$GATE_PG_HOST" "$1" >/etc/pgbouncer/pgbouncer.ini
  )
  run pgbouncer pgbouncer /etc/pgbouncer/pgbouncer.ini
}

start_caddy() {
  SIGNOZ_API_KEY=$1
  export SIGNOZ_API_KEY
  run caddy caddy run --config "$caddyfile"
}

[ -z "${GATE_PG:-}" ] || when_keyed pg start_pgbouncer
[ -z "${GATE_SIGNOZ:-}" ] || when_keyed signoz start_caddy

wait
