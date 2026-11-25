#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
mise run host
mise run build
mkdir -p deploy/artifacts
echo "place any shared runtime image archives in deploy/artifacts/runtime/ before building the AMI"
