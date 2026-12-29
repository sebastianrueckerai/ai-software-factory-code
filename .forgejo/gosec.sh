#!/usr/bin/env bash
# gosec over the packages `go list ./...` names in the module of the
# working directory, or over those the space-separated GOSEC_PACKAGES
# names: the one way pr.yml's check job, main's CI and `bash check` run it. It lives in .forgejo, which no agent branch may
# change, since it runs every pull request's scan and main's. The
# arguments are the gosec command: the runner image's binary, or a go run
# of its version.
#
# go/packages hands gosec a package as the absolute paths of its files and
# splits a list past 16383 characters into separate go list calls, each its
# own package: each part misses the others' names, so gosec reports type
# errors and skips the package's analysis. gosec therefore runs from a
# short link to the checkout, made for the run. A checkout whose own path is
# as short needs none, and there gosec reads the packages go vet compiled:
# a compiled package holds its path. A package whose list
# would still pass the limit there is refused before it runs. gosec runs
# without -quiet, so those errors fail every run; its progress lines (a
# line for each file, each package, each directory and its rule sets) are
# left out, since a passing run printed about 1,000 words of them into an
# agent's context.
set -euo pipefail
: "${1:?usage: .forgejo/gosec.sh <gosec command>, run from the module root}"
if [ ${#PWD} -gt 20 ]; then
  root=$(pwd -P)
  tmp=$(mktemp -d /tmp/gosec.XXXXXX)
  trap 'rm -rf "$tmp"' EXIT
  ln -s "$root" "$tmp/s"
  cd "$tmp/s"
fi
# each package: its import path, its directory and the paths of the files
# gosec checks
read -ra want <<<"${GOSEC_PACKAGES:-./...}"
pkgs=$(go list -f '{{$d := .Dir}}{{.ImportPath}} {{.Dir}}{{range .GoFiles}} {{$d}}/{{.}}{{end}}{{range .CgoFiles}} {{$d}}/{{.}}{{end}}' "${want[@]}")
over=$(awk '{ n = 0; for (i = 3; i <= NF; i++) n += length($i) + 1; if (n > 16383) print $1, n }' <<<"$pkgs")
if [ -n "$over" ]; then
  while read -r pkg n; do
    echo "package $pkg lists $n characters of file paths from $PWD, past go/packages' 16383: gosec would type-check it in parts. Split the package." >&2
  done <<<"$over"
  exit 1
fi
mapfile -t dirs < <(awk 'NF > 2 { print $2 }' <<<"$pkgs")
{ "$@" "${dirs[@]}" 2>&1 1>&3 3>&- | { grep --line-buffered -v -E '^\[gosec\] .* (Checking file|Checking package|Import directory|(Including|Excluding) (rules|analyzers)): ' || true; } >&2; } 3>&1
