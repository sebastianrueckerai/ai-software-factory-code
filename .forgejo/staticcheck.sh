#!/usr/bin/env bash
# staticcheck over the module in the working directory, or over the module
# in the directory the argument names: the one way pr.yml's check job,
# main's CI and `bash check` run it, at the version of tool-versions. It
# lives in .forgejo, which no agent branch may change.
#
# The set of checks is this flag and no staticcheck.conf. staticcheck takes
# a file below the user's cache directory for a file of the build cache and
# reads no staticcheck.conf for it, and the runner checks a pull request out
# below that directory: there every default check ran.
set -euo pipefail
version=$(sed -n 's/^STATICCHECK=//p' tool-versions)
cd "${1:-.}"
go run "honnef.co/go/tools/cmd/staticcheck@$version" -checks 'SA*,U1000' ./...
