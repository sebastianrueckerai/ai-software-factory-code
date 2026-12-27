#!/usr/bin/env bash
# The programs that examine what is no Go code, one for each call: the one
# way pr.yml's check job, main's CI and `bash check` run them, so each
# caller names the program that failed. It lives in .forgejo, which no agent
# branch may change.
#   .forgejo/lint.sh <program> <base>   shellcheck, shfmt, hadolint, squawk,
#                                       gitleaks, biome, tsc or guarded. squawk
#                                       reads the migrations added since <base>,
#                                       gitleaks the commits since it.
#   .forgejo/lint.sh fix                shfmt and Biome correct what they can.
# The images hold shellcheck, hadolint, squawk, biome, tsc and kubectl as binaries.
# shfmt and gitleaks run by go run at the versions of tool-versions. A biome
# or a tsc of another version than Dockerfile.runner's ARG and the plugin's
# package.json name fails by name, before it examines anything.
set -euo pipefail
: "${1:?usage: .forgejo/lint.sh <program> <base>, or .forgejo/lint.sh fix, run from the repository root}"
shfmt=(go run "mvdan.cc/sh/v3/cmd/shfmt@$(sed -n 's/^SHFMT=//p' tool-versions)")
# the shell scripts are found by their shebang, not by their suffix
shells() {
  local f first
  list=()
  while IFS= read -r -d '' f; do
    [ -f "$f" ] || continue
    IFS= read -r first <"$f" || true
    if [[ $first =~ ^#!.*[/\ ](ba)?sh([[:space:]]|$) ]]; then list+=("$f"); fi
  done < <(git ls-files -z -- . ':(exclude,glob)**/testdata/**')
}
# pinned <version> <where it is named> <program> <args>: the program names that version
pinned() {
  local got
  command -v "$3" >/dev/null || {
    echo "$3 is not installed" >&2
    return 1
  }
  got=$("${@:3}" 2>&1 | grep -o '[0-9][0-9.]*' | head -n 1) || true
  if [ "$got" != "$1" ]; then
    echo "$3 is version ${got:-unknown} here, $2 holds $1" >&2
    return 1
  fi
}
biome_pinned() { pinned "$(sed -n 's/^ARG BIOME_VERSION=//p' Dockerfile.runner)" Dockerfile.runner biome --version; }
case $1 in
  shellcheck)
    shells
    shellcheck -x "${list[@]}"
    ;;
  shfmt)
    shells
    "${shfmt[@]}" -d -i 2 -ci "${list[@]}"
    ;;
  hadolint)
    mapfile -t list < <(git ls-files -- ':(glob)**/Dockerfile*' ':(exclude,glob)**/testdata/**')
    hadolint --no-color "${list[@]}"
    ;;
  squawk)
    # a migration that ran never changes: squawk reads only the added ones
    base=$(git merge-base "${2:?squawk needs the base of the change}" HEAD) || {
      echo "squawk: this clone holds no branch point with $2" >&2
      exit 1
    }
    mapfile -t list < <({
      git diff --name-only --diff-filter=A "$base"
      git ls-files --others --exclude-standard
    } | sort -u | grep -E '^internal/schema/migrations/.*\.sql$' || true)
    # squawk colours its findings also into a pipe: the colour codes and the link codes go
    if [ ${#list[@]} -gt 0 ]; then
      squawk "${list[@]}" | sed -e 's/\x1b\[[0-9;]*m//g' -e 's/\x1b\]8;;[^\x1b]*\x1b\\//g'
    fi
    ;;
  gitleaks)
    go run "github.com/zricethezav/gitleaks/v8@$(sed -n 's/^GITLEAKS=//p' tool-versions)" git --no-banner --no-color --redact --verbose --log-opts="${2:?gitleaks needs the base of the change}..HEAD" .
    ;;
  biome)
    biome_pinned
    biome ci --colors=off .
    ;;
  tsc)
    pinned "$(sed -n 's/^ *"typescript": *"\([^"]*\)".*$/\1/p' opencode-plugin/package.json)" opencode-plugin/package.json tsc --version
    tsc -p internal/console
    # the types of Node sit beside tsc, in the node_modules that npm made
    tsc -p . --typeRoots "$(dirname "$(dirname "$(dirname "$(readlink -f "$(command -v tsc)")")")")/@types"
    ;;
  guarded)
    # Flux applies k8s/ with rights over the whole cluster, so no object of it
    # may reach a namespace that the infra repository guards. Main's CI runs that
    # repository's scripts/guarded-check. The pod of a pull request cannot read
    # the repository, so here no rendered line may name such a namespace, an
    # account group that spans them, or a Flux part, which could apply any path.
    rendered=$(kubectl kustomize k8s)
    found=$(grep -E 'node-update|openbao-unseal|part-guard|namespace: openbao|system:serviceaccounts|system:authenticated|^apiVersion: kustomize\.toolkit\.' <<<"$rendered") || true
    if [ -n "$found" ]; then
      printf 'k8s/ names what only the infra repository may change:\n%s\nMove this object to the infra repository, where a human approves it.\n' "$found" >&2
      exit 1
    fi
    ;;
  fix)
    shells
    "${shfmt[@]}" -w -i 2 -ci "${list[@]}"
    biome_pinned
    # what Biome cannot correct stays for the check to report
    biome check --write --colors=off . || true
    ;;
  *)
    echo "usage: .forgejo/lint.sh <shellcheck|shfmt|hadolint|squawk|gitleaks|biome|tsc|guarded> <base>, or .forgejo/lint.sh fix" >&2
    exit 2
    ;;
esac
