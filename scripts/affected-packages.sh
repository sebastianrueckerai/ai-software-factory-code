#!/usr/bin/env bash
# scripts/affected-packages.sh <base> prints the Go packages a change since
# its branch point with base reaches, on one line, ./... for the whole
# suite, or nothing when no package reads the change; why goes to stderr.
# Commits base gained after the branch point are
# not the change. The change is the work tree's, untracked files included:
# uncommitted work counts, and a CI checkout's work tree is its
# HEAD. pr.yml runs the base's copy.
# One rule covers every input the package walk cannot see — workflows,
# scripts, Dockerfiles, migrations, testdata, go.mod, a Markdown file,
# which a package may embed or a test may read by its path: any non-Go file
# in the diff selects the whole suite, as does any surprise in the walk.
# Fail open to more testing, never less. One exception: a diff confined
# to k8s/ selects the packages with a test file that opens it by a path
# relative to its package ("../../k8s/..."); a roll cut from a green main
# need not re-run the whole suite for a manifest tweak.
set -euo pipefail
base=${1:?usage: $0 <base>}
cd "$(git rev-parse --show-toplevel)"
full() {
  echo "$1: full suite" >&2
  echo "./..."; exit 0
}
point=$(git merge-base "$base" HEAD) || full "no branch point with $base"
changed=$({
  git diff --name-only "$point"
  git ls-files --others --exclude-standard
} | sort -u) || full "cannot diff against $base"
echo "changed files:" >&2
echo "$changed" >&2
[ -n "$changed" ] || full "empty diff"
# grep reads a here-string, not a pipe: a grep that stops at its first match
# would fail the pipe's writer under pipefail, and ! would take that for no
# match
if ! grep -qv '^k8s/' <<<"$changed"; then
  # git grep exits 1 when nothing matches
  readers=$({ git grep --untracked -lE '"(\.\./)+k8s/' -- '*_test.go' || [ $? -eq 1 ]; } | xargs -r -n1 dirname | sort -u | sed 's|^|./|') ||
    full "cannot find the tests that read k8s/"
  pkgs=$(xargs -r go list <<<"$readers" | paste -sd' ') ||
    full "go list failed on a package that reads k8s/"
  echo "a diff confined to k8s/: the packages whose tests read it: ${pkgs:-none}" >&2
  [ -z "$pkgs" ] || echo "$pkgs"
  exit 0
fi
if grep -qvE '\.go$' <<<"$changed"; then full "a non-Go input changed"; fi
mapfile -t dirs < <(echo "$changed" | while IFS= read -r f; do dirname "$f"; done | sort -u)
for d in "${dirs[@]}"; do
  compgen -G "$d/*.go" >/dev/null || full "$d holds no Go files"
done
changed_pkgs=$(go list "${dirs[@]/#/.\/}" 2>/dev/null) || full "go list failed on a changed directory"
pkgs=$(
  go list -test -f '{{.ImportPath}} {{join .Deps " "}}' ./... 2>/dev/null |
    awk -v changed="$changed_pkgs" '
      BEGIN { n = split(changed, c, " "); for (i = 1; i <= n; i++) want[c[i]] = 1 }
      $1 ~ /\.test$/ {
        p = substr($1, 1, length($1) - 5)
        for (i = 2; i <= NF; i++) if ($i in want) { print p; break }
      }
      END { for (p in want) print p }
    ' | sort -u
) || pkgs=""
[ -n "$pkgs" ] || full "the walk named no package"
pkgs=$(printf '%s\n' "$pkgs" | paste -sd' ')
echo "packages to test: $pkgs" >&2
echo "$pkgs"
