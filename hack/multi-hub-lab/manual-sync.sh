#!/usr/bin/env bash
# Starts a user-style sync operation on one hub (what "Sync" in the UI writes):
# the app's own source at its targetRevision, initiated by a user. Leaves
# auto-sync settings alone. REV syncs to that revision instead (a SHA, short
# or full, or a branch), as `argocd app sync --revision` does.
#   ./manual-sync.sh hub-b
#   REV=8f14e45 ./manual-sync.sh hub-b
set -euo pipefail
hub="${1:?usage: $0 HUB}"
rev="${REV:-}"
kubectl --context "kind-$hub" -n argocd patch application lab-app --type merge -p \
  "{\"operation\":{\"sync\":{\"prune\":true${rev:+,\"revision\":\"$rev\"}},\"initiatedBy\":{\"username\":\"lab-manual-sync\"}}}"
echo "manual sync${rev:+ to $rev} requested on $hub at $(date -u +%H:%M:%SZ)"
