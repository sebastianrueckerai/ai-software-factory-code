#!/usr/bin/env bash
# roll.sh staging|prod DIGEST: asks factoryd to roll deploy/<env> of the
# commit this run built to the image DIGEST. factoryd commits it on the branch
# deploy, which Flux applies. It writes superseded=true to the step's outputs
# when main moved past the commit, and held=true when production is held.
# roll.sh revert staging|prod DIGEST: asks factoryd to take that roll back.
# ROLL_NOTE, when set, ends the commit's message. No job holds a login for the
# branch: factory-token belongs to this one job, and factoryd takes the commit
# from its own record of the run. The same ask again gets the same answer, so
# curl asks again on a 5xx answer and on every broken connection: a factoryd that
# restarts costs only time. A refusal (4xx) ends the step.
# Registration seeds this file without the executable bit (the contents API
# writes mode 100644): ci.yml calls it as bash .forgejo/roll.sh.
set -euo pipefail
revert=false
if [ "${1:-}" = revert ]; then
  revert=true; shift
fi
answer=$(mktemp)
code=$(curl -sS -m 120 --retry 20 --retry-delay 15 --retry-all-errors -o "$answer" -w '%{http_code}' \
  -H "Authorization: Bearer $(cat "$RUN_LOGINS/factory-token")" \
  --data-urlencode "env=$1" --data-urlencode "digest=$2" --data-urlencode "revert=$revert" --data-urlencode "note=${ROLL_NOTE:-}" \
  "$DEPLOY_URL") || true
cat "$answer"
echo
if [ "$code" != 200 ]; then
  echo "factoryd answered ${code:-nothing} at $DEPLOY_URL: the $1 roll of $2 is not done"; exit 1
fi
for flag in superseded held; do
  if grep -q "\"$flag\":true" "$answer"; then echo "$flag=true" >>"${GITHUB_OUTPUT:-/dev/null}"; fi
done
