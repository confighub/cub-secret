server="${CUB_SERVER:-${CONFIGHUB_URL:-}}"
#!/bin/bash
# Copyright (C) ConfigHub, Inc.
# SPDX-License-Identifier: MIT

# End-to-end test for the cub secret plugin: the keys that ExternalSecrets and
# SecretProviderClasses in Units name are listed as secrets, with the store resolved when its
# SecretStore is held in ConfigHub, and the scopes select the resources the keys are read from.
#
# It creates two Spaces and leaves them in place, so run it against a server for testing, never
# a real organization. CUB names the cub to use, already logged in to that server, and CUB_SERVER
# the server's URL, which has to be a local one. The plugin is run as cub runs it, with the
# server and token in the environment.
set -euo pipefail

CUB="${CUB:-cub}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DATA="${REPO_ROOT}/testdata"
PLUGIN="${REPO_ROOT}/bin/cub-secret"

(cd "${REPO_ROOT}" && go build -o "${PLUGIN}" .)

server="$($CUB context get -o jq='.Coordinate.ServerURL' 2>/dev/null || true)"
server="${CUB_SERVER:-$server}"
case "${server}" in
  http://localhost:*|http://127.0.0.1:*) ;;
  *) echo "ERROR: refusing to run against '${server}'; this test wants a local server" >&2; exit 1 ;;
esac
export CUB_SERVER="${server}"
CUB_TOKEN="$($CUB auth get-token)"
export CUB_TOKEN

secret() { "${PLUGIN}" "$@"; }

# check <expected> <jq expression> <cub secret list arguments...>
check() {
  local expected="$1" expression="$2" value
  shift 2
  value="$(secret list "$@" -o jq="${expression}")"
  if [[ "${value}" != "${expected}" ]]; then
    echo "ERROR: cub secret list $* -o jq='${expression}' returned '${value}', expected '${expected}'" >&2
    exit 1
  fi
}

SPACE="secret-test-${RANDOM}"
CSI_SPACE="${SPACE}-csi"
$CUB space create "${SPACE}" >/dev/null
$CUB space create "${CSI_SPACE}" >/dev/null

# SecretStore app/aws-ssm: AWS Parameter Store with the key prefix /env.
$CUB unit create --space "${SPACE}" store "${DATA}/store.yaml" >/dev/null
# ExternalSecret app/app-secrets reads /app/token and /shared/key from that store.
# ExternalSecret worker/worker-secrets reads /shared/key and /worker/queue-password from
# ClusterSecretStore cluster-store, which no Unit holds.
$CUB unit create --space "${SPACE}" secrets "${DATA}/external-secrets.yaml" >/dev/null

echo "=== ExternalSecrets ==="
# /shared/key is read from two different stores, so it is two secrets.
check 4 'length' --space "${SPACE}"
check "true" '.[] | select(.Key == "/env/app/token") | .Store.Resolved' --space "${SPACE}"
check "aws ParameterStore us-east-2" \
  '.[] | select(.Key == "/env/app/token") | .Store | "\(.Provider) \(.Service) \(.Region)"' --space "${SPACE}"
check "app-env TOKEN" \
  '.[] | select(.Key == "/env/app/token") | .UsedBy[0] | "\(.Secret) \(.SecretKey)"' --space "${SPACE}"
# The ClusterSecretStore is in no Unit: named as referenced, with no prefix to apply.
check "false ClusterSecretStore cluster-store" \
  '.[] | select(.Key == "/worker/queue-password") | .Store | "\(.Resolved) \(.Kind) \(.Name)"' --space "${SPACE}"
# A target name left out defaults to the ExternalSecret's name.
check "worker-secrets" '.[] | select(.Key == "/worker/queue-password") | .UsedBy[0].Secret' --space "${SPACE}"

echo "=== Scopes ==="
check 2 'length' --space "${SPACE}" --namespace app
check 2 'length' --space "${SPACE}" --where "ResourceName = 'worker/worker-secrets'"
check 4 'length' --space "${SPACE}" --where "Unit.Slug = 'secrets'"
check 0 'length' --space "${SPACE}" --where "Unit.Slug = 'store'"
check 2 'length' --space "${SPACE}" --where-resource "spec.secretStoreRef.kind = 'ClusterSecretStore'"
# The store is still resolved when the scope leaves its own Unit out.
check "true" '.[0].Store.Resolved' --space "${SPACE}" --namespace app

echo "=== Output formats ==="
names="$(secret list --space "${SPACE}" -o name | sort | tr '\n' ' ')"
if [[ "${names}" != "/env/app/token /env/shared/key /shared/key /worker/queue-password " ]]; then
  echo "ERROR: -o name returned '${names}'" >&2
  exit 1
fi
rows="$(secret list --space "${SPACE}" --no-headers | wc -l | tr -d ' ')"
if [[ "${rows}" != "4" ]]; then
  echo "ERROR: the table has ${rows} rows, expected 4" >&2
  exit 1
fi
if secret list --space "${SPACE}" -o custom-columns=Key 2>/dev/null; then
  echo "ERROR: an output format that is not offered should be refused" >&2
  exit 1
fi

echo "=== SecretProviderClasses ==="
# Class app/app-aws names a Secrets Manager secret and a Parameter Store parameter, class
# app/app-vault names a Vault path, and class app/app-azure is of a provider that is not read.
$CUB unit create --space "${CSI_SPACE}" classes "${DATA}/provider-classes.yaml" >/dev/null
# A Deployment and a CronJob mount app-aws. Nothing mounts app-vault.
$CUB unit create --space "${CSI_SPACE}" workloads "${DATA}/workloads.yaml" >/dev/null

check 3 'length' --space "${CSI_SPACE}" 2>/dev/null
check 1 'length' --space "${CSI_SPACE}" --where-resource "spec.provider = 'vault'"
# The class itself says where its keys live.
check "aws SecretsManager us-east-2" \
  '.[] | select(.Key == "app/database") | .Store | "\(.Provider) \(.Service) \(.Region)"' --space "${CSI_SPACE}" 2>/dev/null
check "vault https://vault.example.com:8200" \
  '.[] | select(.Key == "secret/data/app/database") | .Store | "\(.Provider) \(.Address)"' --space "${CSI_SPACE}" 2>/dev/null
# The field copied into a Kubernetes Secret is a use of its own.
check "password app-env DB_PASSWORD" \
  '.[] | select(.Key == "app/database") | .UsedBy[] | select(.Secret != null) | "\(.Property) \(.Secret) \(.SecretKey)"' \
  --space "${CSI_SPACE}" 2>/dev/null
# The workloads mounting a class are found in their own Unit, whatever their kind.
check "CronJob/app/report Deployment/app/app" \
  '.[] | select(.Key == "/app/token") | .UsedBy[0].MountedBy | join(" ")' --space "${CSI_SPACE}" 2>/dev/null
check "0" '.[] | select(.Key == "secret/data/app/database") | .UsedBy[0].MountedBy | length' --space "${CSI_SPACE}" 2>/dev/null
# A class that cannot be read is reported, and the rest are still listed.
if ! secret list --space "${CSI_SPACE}" 2>&1 >/dev/null | grep -q 'provider "azure" is not read yet'; then
  echo "ERROR: no note about the SecretProviderClass that was left out" >&2
  exit 1
fi

echo "=== cub secret plugin tests passed ==="
