#!/usr/bin/env bash
# Run Terraform in the test image against the provider built from this directory.
# Manual use: scripts/tf.sh init|plan|apply|destroy ...   (runs in examples/basic)
# Env: OHAPI_API_URL (default http://127.0.0.1:3000), OHAPI_TOKEN, OHAPI_ORGANIZATION_ID, and
#      TF_VAR_* for the example. The provider is built into the container and used through a
#      dev_override, so `terraform init` is not needed (and prints a warning).
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export OHAPI_API_URL="${OHAPI_API_URL:-http://127.0.0.1:3000}"
: "${OHAPI_TOKEN:?OHAPI_TOKEN is required}"
: "${OHAPI_ORGANIZATION_ID:?OHAPI_ORGANIZATION_ID is required}"

docker build -f "$HERE/scripts/Dockerfile.test" -t ohapi-tf-test "$HERE/scripts/" >/dev/null

# -e NAME with no value inherits from the environment: the token is never in argv.
docker run --rm --network host -v "$HERE:/src:Z" -w /src \
  -v ohapi-gomod:/go/pkg/mod -v ohapi-gocache:/root/.cache/go-build \
  -e CHECKPOINT_DISABLE=1 -e OHAPI_API_URL -e OHAPI_TOKEN -e OHAPI_ORGANIZATION_ID \
  -e TF_VAR_organization_id="$OHAPI_ORGANIZATION_ID" \
  ohapi-tf-test sh -c '
    go build -o /tmp/tf-bin/terraform-provider-ohapi . || exit 1
    cat > /tmp/tfrc <<RC
provider_installation {
  dev_overrides {
    "obsidian-heron/ohapi" = "/tmp/tf-bin"
  }
  direct {}
}
RC
    cd examples/basic
    TF_CLI_CONFIG_FILE=/tmp/tfrc terraform "$@"
    rc=$?
    chown -R "$(stat -c %u:%g /src)" /src/examples 2>/dev/null
    exit $rc' sh "$@"
