#!/usr/bin/env bash
# scripts/touched-packages.sh <base> prints the Go packages a change since its
# branch point with base touched, on one line, or nothing; why goes to stderr.
# The change is the work tree's, untracked files included. A file touches the
# package of the nearest folder at or above it that holds a .go file and lies
# in no testdata folder. A folder go list names no package for is left out.
set -euo pipefail
base=${1:?usage: $0 <base>}
cd "$(git rev-parse --show-toplevel)"
point=$(git merge-base "$base" HEAD) || {
  echo "no branch point with $base" >&2
  exit 1
}
# without --no-renames a moved file hides the folder it left
changed=$(git -c core.quotePath=false diff --no-renames --name-only "$point" &&
  git -c core.quotePath=false ls-files --others --exclude-standard)
echo "changed files:" >&2
echo "$changed" >&2
dirs=()
while IFS= read -r f; do
  [ -n "$f" ] || continue
  d=/$f
  d=${d%/*}/
  d=${d%%/testdata/*}
  d=.${d%/}
  while [ "$d" != . ] && ! compgen -G "$d/*.go" >/dev/null; do d=${d%/*}; done
  if compgen -G "$d/*.go" >/dev/null; then dirs+=("$d"); fi
done <<<"$changed"
pkgs=()
while IFS= read -r d; do
  [ -n "$d" ] || continue
  if pkg=$(go list "$d" 2>/dev/null); then
    pkgs+=("$pkg")
  else
    echo "$d: go list names no package here: its tests do not run" >&2
  fi
done < <(printf '%s\n' "${dirs[@]}" | sort -u)
echo "touched packages: ${pkgs[*]:-none}" >&2
[ ${#pkgs[@]} -eq 0 ] || echo "${pkgs[*]}"
