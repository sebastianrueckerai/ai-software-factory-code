#!/bin/sh
# The read gate's program: kubectl proxy, which refuses every write, git
# daemon, which refuses every push, the loop that keeps the served copies
# current, and pgbouncer and caddy when the pod asks for them and holds the
# key. It ends when one of them ends, so the pod starts again.
set -eu

git_dir=${GATE_GIT_DIR:-/srv/git}
keys=${GATE_KEYS:-/keys}
known_hosts=${GATE_KNOWN_HOSTS:-/known_hosts/known_hosts}
caddyfile=${GATE_CADDYFILE:-/etc/caddy/Caddyfile}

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

if [ -n "${GATE_PG:-}" ]; then
  if [ -s "$keys/pg" ]; then
    password=$(cat "$keys/pg")
    (
      umask 077
      printf '[databases]\ngateway = host=%s port=%s user=factory_reader password=%s\n\n[pgbouncer]\nlisten_addr = 0.0.0.0\nlisten_port = 6432\nauth_type = any\n' \
        "$GATE_PG_HOST" "${GATE_PG_PORT:-5432}" "$password" >/etc/pgbouncer/pgbouncer.ini
    )
    run pgbouncer pgbouncer /etc/pgbouncer/pgbouncer.ini
  else
    log "pgbouncer stays off: $keys/pg is missing or empty"
  fi
fi

if [ -n "${GATE_SIGNOZ:-}" ]; then
  if [ -s "$keys/signoz" ]; then
    SIGNOZ_API_KEY=$(cat "$keys/signoz")
    export SIGNOZ_API_KEY
    run caddy caddy run --config "$caddyfile"
  else
    log "caddy stays off: $keys/signoz is missing or empty"
  fi
fi

wait
