#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
mise run host
mise run build
mkdir -p deploy/artifacts
podman save --format oci-archive -o deploy/artifacts/host-image.tar localhost/vst-demo-host:dev
echo "wrote deploy/artifacts/host-image.tar"
echo "place any shared runtime image archives in deploy/artifacts/runtime/ before building the AMI"
