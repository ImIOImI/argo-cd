#!/usr/bin/env bash
# Pushes one commit that changes only the multi-source app's values
# (ms/values/values.yaml: generation N -> N+1).
set -euo pipefail
cd "$(dirname "$0")"
f=ms/values/values.yaml
cur=$(sed -n 's/^generation: "\([0-9]*\)"/\1/p' "$f")
next=$((cur + 1))
sed -i "s/^generation: \"${cur}\"/generation: \"${next}\"/" "$f"
git add "$f"
git commit -q -m "lab: lab-ms values generation ${next}"
git push -q
echo "pushed lab-ms generation ${next} at $(date -u +%H:%M:%S)"
