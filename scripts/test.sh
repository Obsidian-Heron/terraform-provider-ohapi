#!/usr/bin/env bash
# The whole gate for the Terraform provider.
#
# Usage: scripts/test.sh [--unit | --acc]      (default: both)
# Env:   OHAPI_API_URL   default http://127.0.0.1:3000
#        OHAPI_TOKEN, OHAPI_ORGANIZATION_ID, OHAPI_DUAL_CONTROL_ORGANIZATION_ID, OHAPI_DUAL_CONTROL_PROJECT_ID
#                       if unset, `npm run acc:seed` (run from the repository root) provides them
#        KEEP_ACC_SEED=1 skip the --clean on exit
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
cd "$HERE"

MODE="both"
case "${1:-}" in
  --unit) MODE="unit" ;;
  --acc) MODE="acc" ;;
  "") ;;
  *) echo "Usage: scripts/test.sh [--unit | --acc]" >&2; exit 2 ;;
esac

step() { printf '\n==> %s\n' "$*"; }

export OHAPI_API_URL="${OHAPI_API_URL:-http://127.0.0.1:3000}"

# CHECKPOINT_DISABLE is for the Terraform CLI binary the acceptance tests drive: it otherwise calls
# checkpoint.hashicorp.com for version checks on every run. The provider itself phones nowhere.
docker_run() {
  docker run --rm --network host -v "$HERE:/src:Z" -w /src \
    -v ohapi-gomod:/go/pkg/mod -v ohapi-gocache:/root/.cache/go-build \
    -e CHECKPOINT_DISABLE=1 "$@"
}

step "Build the test image"
docker build -f scripts/Dockerfile.test -t ohapi-tf-test scripts/ >/dev/null

if [ "$MODE" != "acc" ]; then
  step "Unit tests: vet, test, build, go mod tidy is a no-op"
  # The container sees only this directory, not the git repository, so compare the files directly.
  docker_run ohapi-tf-test sh -c '
    cp go.mod /tmp/go.mod.before && { cp go.sum /tmp/go.sum.before 2>/dev/null || : > /tmp/go.sum.before; }
    go vet ./... && go test ./... && go build -o dist/terraform-provider-ohapi . &&
    go mod tidy && cmp go.mod /tmp/go.mod.before && cmp go.sum /tmp/go.sum.before
    rc=$?
    # The container runs as root; hand anything it wrote back to the owner of the directory.
    chown -R "$(stat -c %u:%g /src)" /src/dist /src/go.mod /src/go.sum 2>/dev/null
    exit $rc'
fi

if [ "$MODE" = "unit" ]; then
  exit 0
fi

step "Dev server check"
status="$(curl -fsS -o /dev/null -w '%{http_code}' "$OHAPI_API_URL/api/v1/me" 2>/dev/null || true)"
if [ "$status" != "401" ]; then
  # curl -f turns the expected 401 into an error; re-ask without -f to read the code.
  status="$(curl -sS -o /dev/null -w '%{http_code}' "$OHAPI_API_URL/api/v1/me" 2>/dev/null || true)"
fi
if [ "$status" != "401" ]; then
  echo "Start the dev server: \`npm run dev\` in the repository root, with .env pointing at the local dev Postgres." >&2
  exit 2
fi

if [ -z "${OHAPI_TOKEN:-}" ]; then
  step "Seed guard control: a database host that only starts like 127.0.0.1 must be refused"
  # The naive guard is an `includes`/prefix test. Show that it lets the evil host through, so this
  # control fails the day the guard is weakened to one.
  evil_url='postgres://u:p@127.0.0.1.evil.example/db'
  if [[ "$evil_url" != *127.0.0.1* ]]; then
    echo "control failed: the naive host test should accept $evil_url." >&2
    exit 1
  fi
  # Connections to the dev database, excluding this probe. A refused run must open none.
  db_conns() {
    (cd "$ROOT" && node --env-file=.env -e '
      const { Client } = require("pg");
      const c = new Client({ connectionString: process.env.DATABASE_URL });
      c.connect()
        .then(() => c.query("select count(*)::int as n from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()"))
        .then((r) => { console.log(r.rows[0].n); return c.end(); })
        .catch(() => process.exit(1))')
  }
  before="$(db_conns)"
  # Node's --env-file does not override a variable that is already set, so this reaches the guard.
  set +e
  DATABASE_URL="$evil_url" npm --prefix "$ROOT" run -s acc:seed >/dev/null 2>&1
  guard=$?
  set -e
  after="$(db_conns)"
  if [ "$guard" != "2" ]; then
    echo "acc:seed must exit 2 for a non-local database host, not $guard." >&2
    exit 1
  fi
  if [ "$before" != "$after" ]; then
    echo "acc:seed opened a database connection before it refused ($before -> $after)." >&2
    exit 1
  fi

  step "Seed the acceptance fixtures"
  if [ "${KEEP_ACC_SEED:-}" != "1" ]; then
    trap '(cd "$ROOT" && npm run -s acc:seed -- --clean) || true' EXIT
  fi
  eval "$(cd "$ROOT" && npm run -s acc:seed)"
fi
: "${OHAPI_ORGANIZATION_ID:?OHAPI_ORGANIZATION_ID is required}"
: "${OHAPI_DUAL_CONTROL_ORGANIZATION_ID:?OHAPI_DUAL_CONTROL_ORGANIZATION_ID is required}"
: "${OHAPI_DUAL_CONTROL_PROJECT_ID:?OHAPI_DUAL_CONTROL_PROJECT_ID is required}"

# The bearer goes to curl on stdin (printf is a builtin), never in argv where /proc would show it.
me="$(printf 'header = "Authorization: Bearer %s"\n' "$OHAPI_TOKEN" | curl -sS -K - -o /dev/null -w '%{http_code}' "$OHAPI_API_URL/api/v1/me")"
if [ "$me" != "200" ]; then
  echo "GET /api/v1/me with the acceptance token answered $me, not 200." >&2
  exit 2
fi

step "Acceptance tests"
# -e NAME with no value inherits from the environment: the token is never in argv.
docker_run -e TF_ACC=1 -e TF_ACC_TERRAFORM_PATH=/usr/local/bin/terraform \
  -e OHAPI_API_URL -e OHAPI_TOKEN -e OHAPI_ORGANIZATION_ID -e OHAPI_DUAL_CONTROL_ORGANIZATION_ID -e OHAPI_DUAL_CONTROL_PROJECT_ID \
  ohapi-tf-test go test ./internal/provider -run 'TestAcc' -v -timeout 20m
