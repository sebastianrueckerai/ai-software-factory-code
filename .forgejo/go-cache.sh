#!/usr/bin/env bash
# The packs of compiled Go packages in the build cache store, which main's
# check writes: `main` for the checks of pull requests, `race` for its own.
#   .forgejo/go-cache.sh get <pack>   unpacks the pack into GOCACHE
#   .forgejo/go-cache.sh put <pack>   packs what the run used of GOCACHE
# Neither fails its job: without a pack a check compiles everything.
set -euo pipefail
export repo=build-cache.forgejo.svc.cluster.local:5000/cache/go-build file=${GOCACHE:?}.tgz pack=${2:?usage: .forgejo/go-cache.sh <get|put> <pack>}
case $1 in
  get)
    # crane ends with an error when the bytes do not have the digest the
    # manifest names, and then nothing is unpacked. tar -m dates the entries
    # now, or Go would delete those of a pack older than five days. Then each
    # entry is dated two hours back: Go dates the ones it uses anew, and put
    # drops the rest.
    timeout -k 5 60 bash -euo pipefail -c '
      layer=$(crane manifest --insecure "$repo:$pack" | grep -o "sha256:[0-9a-f]\{64\}" | tail -n 1)
      crane blob --insecure "$repo@$layer" >"$file"
      mkdir -p "$GOCACHE"
      tar -xzmf "$file" -C "$GOCACHE"
      find "$GOCACHE" -mindepth 2 -maxdepth 2 -exec touch -d "2 hours ago" {} +
      echo "Go build cache $pack: $layer, unpacked after $SECONDS s"' ||
      echo "::warning::no Go build cache $pack from main, or not all of it: this check compiles what is missing"
    ;;
  put)
    timeout -k 5 300 bash -euo pipefail -c '
      find "$GOCACHE" -mindepth 2 -maxdepth 2 -mmin +90 -exec rm -r {} +
      tar -I "gzip -1" -cf "$file" -C "$GOCACHE" .
      crane append --insecure -f "$file" -t "$repo:$pack"
      echo "Go build cache $pack: $(stat -c %s "$file") bytes, packed after $SECONDS s"' ||
      echo "::warning::no new Go build cache $pack"
    ;;
esac
rm -f "$file"
