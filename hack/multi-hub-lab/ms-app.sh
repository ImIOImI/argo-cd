#!/usr/bin/env bash
# Creates the multi-source lab app lab-ms on every hub: the chart in
# ms/chart and its values in ms/values (a ref source), both from this repo
# and branch, deployed to namespace lab-ms with automated sync and
# self-heal. ./ms-app.sh delete removes it (without cascading).
set -euo pipefail
cd "$(dirname "$0")"
for h in ${HUBS:-$(./lab-hubs.sh)}; do
  ctx="kind-$h"
  if [ "${1:-}" = delete ]; then kubectl --context "$ctx" -n argocd delete application lab-ms --wait=false; continue; fi
  repo=$(kubectl --context "$ctx" -n argocd get application lab-app -o jsonpath='{.spec.source.repoURL}')
  rev=$(kubectl --context "$ctx" -n argocd get application lab-app -o jsonpath='{.spec.source.targetRevision}')
  kubectl --context "$ctx" apply -f - <<EOF2
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: lab-ms
  namespace: argocd
  annotations:
    # Both the chart's own path and the values path (absolute, from the repo
    # root): with only ".", a values-only commit looks like no change.
    argocd.argoproj.io/manifest-generate-paths: .;/hack/multi-hub-lab/ms/values
spec:
  project: default
  sources:
    - repoURL: ${repo}
      targetRevision: ${rev}
      path: hack/multi-hub-lab/ms/chart
      helm:
        valueFiles:
          - \$values/hack/multi-hub-lab/ms/values/values.yaml
    - repoURL: ${repo}
      targetRevision: ${rev}
      ref: values
  destination:
    name: spoke
    namespace: lab-ms
  syncPolicy:
    automated: {prune: true, selfHeal: true}
    syncOptions: [CreateNamespace=true]
EOF2
done
