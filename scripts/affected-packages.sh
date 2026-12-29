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
# Fail open to more testing, never less. Two exceptions, each naming its
# readers by a path relative to their package ("../../k8s/..."):
#   docs/manual/  a page adds the packages with a Go file that opens the
#                 manual, and the packages that embed it with their
#                 importers;
#   k8s/          a diff confined to k8s/ (beside manual pages) selects the
#                 packages with a test file that opens it; a roll cut from a
#                 green main need not re-run the whole suite for a manifest
#                 tweak.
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
# readers <regexp> <pathspec>... prints the directory of each file that matches
readers() {
  # git grep exits 1 when nothing matches
  { git grep --untracked -lE "$1" -- "${@:2}" || [ $? -eq 1 ]; } | xargs -r -n1 dirname | sed 's|^|./|'
}
pages=$(awk '/^docs\/manual\// && !/\.go$/' <<<"$changed")
code=$(awk '!/^docs\/manual\// || /\.go$/' <<<"$changed")
read_dirs="" embedders=""
if [ -n "$pages" ]; then
  read_dirs=$(
    readers '"(\.\./)+docs(/?"|/manual["/])|("\.\.", *)+"docs"(\)|, *"manual")' '*.go'
    # the root package needs no ../
    readers '"(\./)?docs/manual["/]' ':(glob)*.go'
  ) || full "cannot find the packages that read docs/manual"
  embedders=$(go list -f '{{range .EmbedFiles}}{{$.Dir}}/{{.}}{{"\t"}}{{$.ImportPath}}{{"\n"}}{{end}}{{range .TestEmbedFiles}}{{$.Dir}}/{{.}}{{"\t"}}{{$.ImportPath}}{{"\n"}}{{end}}{{range .XTestEmbedFiles}}{{$.Dir}}/{{.}}{{"\t"}}{{$.ImportPath}}{{"\n"}}{{end}}' ./... |
    awk -F '\t' -v manual="$PWD/docs/manual/" 'index($1, manual) == 1 { print $2 }' | sort -u | paste -sd' ') ||
    full "cannot find the packages that embed docs/manual"
fi
# grep reads a here-string, not a pipe: a grep that stops at its first match
# would fail the pipe's writer under pipefail, and ! would take that for no
# match
if [ -n "$code" ] && ! grep -qv '^k8s/' <<<"$code"; then
  read_dirs+=$'\n'$(readers '"(\.\./)+k8s/' '*_test.go') || full "cannot find the tests that read k8s/"
  code=""
fi
changed_pkgs=""
if [ -n "$code" ]; then
  if grep -qvE '\.go$' <<<"$code"; then full "a non-Go input changed"; fi
  mapfile -t dirs < <(echo "$code" | while IFS= read -r f; do dirname "$f"; done | sort -u)
  for d in "${dirs[@]}"; do
    compgen -G "$d/*.go" >/dev/null || full "$d holds no Go files"
  done
  changed_pkgs=$(go list "${dirs[@]/#/.\/}" 2>/dev/null) || full "go list failed on a changed directory"
fi
walked=""
if [ -n "$changed_pkgs$embedders" ]; then
  walked=$(
    go list -test -f '{{.ImportPath}} {{join .Deps " "}}' ./... 2>/dev/null |
      awk -v changed="$changed_pkgs $embedders" '
        BEGIN { n = split(changed, c, " "); for (i = 1; i <= n; i++) want[c[i]] = 1 }
        $1 ~ /\.test$/ {
          p = substr($1, 1, length($1) - 5)
          for (i = 2; i <= NF; i++) if ($i in want) { print p; break }
        }
        END { for (p in want) print p }
      '
  ) || walked=""
  [ -n "$walked" ] || full "the walk named no package"
fi
read_pkgs=$(sed '/^$/d' <<<"$read_dirs" | sort -u | xargs -r go list) || full "go list failed on a package that reads the change"
pkgs=$(printf '%s\n' "$walked" "$read_pkgs" | sed '/^$/d' | sort -u | paste -sd' ')
echo "packages to test: ${pkgs:-none}" >&2
[ -z "$pkgs" ] || echo "$pkgs"
