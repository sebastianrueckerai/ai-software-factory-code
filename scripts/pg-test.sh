#!/usr/bin/env bash
# scripts/pg-test.sh <command...> runs the command beside a throwaway
# PostgreSQL 17 server: a temporary directory holds its data and its only
# listener, a unix socket; FACTORYD_TEST_DATABASE_URL and
# GATEWAY_TEST_DATABASE_URL point at the server's postgres database, whose
# superuser postgres needs no password. The server keeps its dynamic
# shared memory in mmap files, not /dev/shm, which a container caps at
# 64 MB. The server stops and the directory goes when the script exits;
# the exit status is the command's. initdb and postgres
# refuse root: run as root, the script runs the server as nobody.
set -euo pipefail
if [ $# -eq 0 ]; then
  echo "usage: $0 <command...>" >&2
  exit 2
fi
PATH=/usr/lib/postgresql/17/bin:$PATH

cleanup() {
  local status=$?
  set +e
  [ -f "$dir/data/postmaster.pid" ] && "${as[@]}" pg_ctl -D "$dir/data" -m immediate stop >/dev/null
  rm -r "$dir"
  exit "$status"
}
as=()
if [ "$(id -u)" -eq 0 ]; then
  as=(runuser -u nobody --)
fi
# A run killed outright skips its trap: its server runs on and its
# directory, over a GiB once the tests made their databases, stays. Each
# directory's name carries its run's process id, and a run ends the server
# and the directory of every run no longer going.
base=${TMPDIR:-/tmp}
for old in "$base"/pg-test.*.*; do
  run=${old##*/pg-test.}
  run=${run%%.*}
  [ -d "$old" ] && [ ! -d "/proc/$run" ] || continue
  server=$(head -n 1 "$old/data/postmaster.pid" 2>/dev/null) || server=
  args=$(tr '\0' ' ' <"/proc/$server/cmdline" 2>/dev/null) || args=
  if [ -n "$server" ] && [[ $args == *"$old/data"* ]]; then
    "${as[@]}" pg_ctl -D "$old/data" -m immediate stop >/dev/null || true
  fi
  rm -rf "$old"
done
dir=$(mktemp -d "$base/pg-test.$$.XXXXXX")
trap cleanup EXIT
if [ "$(id -u)" -eq 0 ]; then
  chown nobody "$dir"
fi

"${as[@]}" initdb -D "$dir/data" -U postgres -A trust -E UTF8 --locale=C -N >/dev/null
# Each CREATE DATABASE writes its template's pages to the WAL, which grew to
# 850 MB in a run's /tmp: a checkpoint every 32 MB keeps it small.
cat >>"$dir/data/postgresql.conf" <<EOF
listen_addresses = ''
unix_socket_directories = '$dir'
fsync = off
max_wal_size = 32MB
min_wal_size = 32MB
dynamic_shared_memory_type = mmap
EOF
if ! "${as[@]}" pg_ctl -D "$dir/data" -l "$dir/server.log" -w start >/dev/null; then
  cat "$dir/server.log" >&2
  exit 1
fi
echo "pg-test.sh: $(postgres --version) on $dir" >&2

export FACTORYD_TEST_DATABASE_URL="postgres:///postgres?host=$dir&user=postgres"
export GATEWAY_TEST_DATABASE_URL=$FACTORYD_TEST_DATABASE_URL
"$@"
