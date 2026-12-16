#!/usr/bin/env bash
# scripts/pg-test.sh <command...> runs the command beside a throwaway
# PostgreSQL 17 server and a throwaway Kubernetes API server, each found on
# PATH. A temporary directory holds their data. PostgreSQL's only listener
# is a unix socket there; FACTORYD_TEST_DATABASE_URL and
# GATEWAY_TEST_DATABASE_URL point at its postgres database, whose
# superuser postgres needs no password. The server keeps its dynamic
# shared memory in mmap files, not /dev/shm, which a container caps at
# 64 MB. kube-apiserver runs on etcd alone, no node and no controller,
# with token and RBAC authorization and its default admission plugins;
# FACTORYD_TEST_APISERVER is its host:port on 127.0.0.1 and
# FACTORYD_TEST_APISERVER_ADMIN a directory holding a system:masters
# token and the CA, as a pod's service-account mount does
# (internal/apiservertest). The servers stop and the directory goes when
# the script exits; the exit status is the command's. initdb and postgres
# refuse root: run as root, the script runs PostgreSQL as nobody.
set -euo pipefail
if [ $# -eq 0 ]; then
  echo "usage: $0 <command...>" >&2
  exit 2
fi
PATH=/usr/lib/postgresql/17/bin:$PATH

for tool in initdb kube-apiserver etcd; do
  command -v "$tool" >/dev/null || { echo "pg-test.sh: no $tool on PATH" >&2; exit 1; }
done

# stop ends the servers of the run in directory $1: PostgreSQL by its pid
# file, kube-apiserver and etcd by theirs when the process still runs
# with that directory on its command line.
stop() {
  local pid args f
  for f in "$1"/kube/*.pid; do
    pid=$(cat "$f" 2>/dev/null) || continue
    args=$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline") || continue
    [[ $args != *"$1/"* ]] || kill -9 "$pid" 2>/dev/null || true
  done
  pid=$(head -n 1 "$1/data/postmaster.pid" 2>/dev/null) || pid=
  args=$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline") || args=
  if [ -n "$pid" ] && [[ $args == *"$1/data"* ]]; then
    "${as[@]}" pg_ctl -D "$1/data" -m immediate stop >/dev/null || true
  fi
}
cleanup() {
  local status=$?
  set +e
  stop "$dir"
  rm -rf "$dir"
  exit "$status"
}
as=()
if [ "$(id -u)" -eq 0 ]; then
  as=(runuser -u nobody --)
fi
# A run killed outright skips its trap: its servers run on and its
# directory, over a GiB once the tests made their databases, stays. Each
# directory's name carries its run's process id, and a run ends the servers
# and the directory of every run no longer going.
base=${TMPDIR:-/tmp}
for old in "$base"/pg-test.*.*; do
  run=${old##*/pg-test.}
  run=${run%%.*}
  [ -d "$old" ] && [ ! -d "/proc/$run" ] || continue
  stop "$old"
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

# Kubernetes: etcd's bbolt maps 10 GiB up front by default, all of it
# resident under gVisor; a 32 MiB quota maps 64 MiB, and the tests write
# under 1 MiB. Both servers start in sessions of their own, as pg_ctl's
# server does, so a run killed with its process group leaves them to the
# next run.
kube=$dir/kube
mkdir -p "$kube/admin"
(setsid etcd --data-dir "$kube/etcd" --log-level error --unsafe-no-fsync --quota-backend-bytes $((32 << 20)) \
  --listen-client-urls "unix://$kube/etcd.sock" --advertise-client-urls "unix://$kube/etcd.sock" \
  --listen-peer-urls "unix://$kube/peer.sock" --initial-advertise-peer-urls "unix://$kube/peer.sock" \
  --initial-cluster "default=unix://$kube/peer.sock" >"$kube/etcd.log" 2>&1 &
  echo $! >"$kube/etcd.pid")
token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
echo "$token,admin,admin,system:masters" >"$kube/tokens.csv"
printf %s "$token" >"$kube/admin/token"
openssl ecparam -name prime256v1 -genkey -noout -out "$kube/sa.key"
# a port taken by another run fails the server at its start: the next try
# draws another
for try in 1 2 3 4 5; do
  port=$((20000 + RANDOM % 30000))
  (setsid kube-apiserver --etcd-servers "unix://$kube/etcd.sock" --bind-address 127.0.0.1 --secure-port "$port" \
    --advertise-address 127.0.0.1 --endpoint-reconciler-type none --cert-dir "$kube/tls" \
    --token-auth-file "$kube/tokens.csv" --authorization-mode RBAC \
    --service-account-issuer https://kubernetes.default.svc --service-account-key-file "$kube/sa.key" \
    --service-account-signing-key-file "$kube/sa.key" --service-cluster-ip-range 10.96.0.0/24 \
    >"$kube/apiserver.log" 2>&1 &
    echo $! >"$kube/apiserver.pid")
  for _ in $(seq 600); do
    curl -fsk -o /dev/null -H "Authorization: Bearer $token" "https://127.0.0.1:$port/readyz" && break 2
    kill -0 "$(cat "$kube/apiserver.pid")" 2>/dev/null || break
    sleep 0.1
  done
  kill -9 "$(cat "$kube/apiserver.pid")" 2>/dev/null || true
  grep -q "address already in use" "$kube/apiserver.log" || break
done
if ! curl -fsk -o /dev/null -H "Authorization: Bearer $token" "https://127.0.0.1:$port/readyz"; then
  tail -n 20 "$kube/etcd.log" "$kube/apiserver.log" >&2
  exit 1
fi
cp "$kube/tls/apiserver.crt" "$kube/admin/ca.crt"
echo "pg-test.sh: $(kube-apiserver --version) and etcd $(etcd --version | sed -n 's/^etcd Version: //p') on 127.0.0.1:$port" >&2

export FACTORYD_TEST_DATABASE_URL="postgres:///postgres?host=$dir&user=postgres"
export GATEWAY_TEST_DATABASE_URL=$FACTORYD_TEST_DATABASE_URL
export FACTORYD_TEST_APISERVER=127.0.0.1:$port FACTORYD_TEST_APISERVER_ADMIN=$kube/admin
"$@"
