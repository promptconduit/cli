#!/usr/bin/env bash
# Stage the Pi package (package.json at the repo root) in dist/pi-package, with
# its own README, so `npm pack` and `npm publish` run there. Publishes nothing.
set -euo pipefail
cd "$(dirname "$0")/.."

out=dist/pi-package
rm -rf "$out"
mkdir -p "$out/cmd" "$out/internal/agentskill"
cp package.json LICENSE "$out/"
cp docs/pi-package.md "$out/README.md"
cp cmd/pi_extension.ts "$out/cmd/"
cp internal/agentskill/SKILL.md "$out/internal/agentskill/"
echo "$out"
