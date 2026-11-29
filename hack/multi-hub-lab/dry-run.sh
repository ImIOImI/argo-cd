#!/usr/bin/env bash
# Starts a dry-run sync of lab-app on one hub (what "Sync" with "Dry run" in
# the UI writes) and prints the result: a dry-run runs even while the app is
# paused (C9). DRY=false starts a real sync instead, for comparison.
#   ./dry-run.sh hub-b
#   DRY=false ./dry-run.sh hub-b
set -uo pipefail
cd "$(dirname "$0")"
hub="${1:?hub}"; ctx="kind-$hub"; dry="${DRY:-true}"
rev=$(kubectl --context "$ctx" -n argocd get application lab-app -o jsonpath='{.spec.source.targetRevision}')
kubectl --context "$ctx" -n argocd patch application lab-app --type=merge \
  -p "{\"operation\":{\"sync\":{\"dryRun\":$dry,\"revision\":\"$rev\"},\"initiatedBy\":{\"username\":\"lab\"}}}" >/dev/null
echo "$(date -u +%T) $hub: started a sync (dryRun=$dry)"
for _ in $(seq 1 60); do
  sleep 1
  [ -z "$(kubectl --context "$ctx" -n argocd get application lab-app -o jsonpath='{.operation}')" ] && break
done
kubectl --context "$ctx" -n argocd get application lab-app -o jsonpath="$hub: phase={.status.operationState.phase} dryRun={.status.operationState.operation.sync.dryRun} message={.status.operationState.message}{'\n'}"
