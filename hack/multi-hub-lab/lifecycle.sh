#!/usr/bin/env bash
# The C8 lifecycle demo: create or delete the test app lab-new on chosen
# hubs only, so the hubs disagree about whether it exists, and show what
# each hub and the spoke think.
#   HUBS=hub-a ./lifecycle.sh create     # lab-new on hub-a only
#   HUBS=hub-b ./lifecycle.sh delete     # cascade delete on hub-b only
#   HUBS=hub-a ./lifecycle.sh orphan     # delete without cascade on hub-a
#   ./lifecycle.sh show                  # APP=lab-git ./lifecycle.sh show
# lab-new is lab-app's spec with destination namespace lab-new and the
# resources finalizer (cascade delete). Votes show their time (UTC).
set -uo pipefail
cd "$(dirname "$0")"
cmd="${1:?usage: $0 create|delete|orphan|show}"
app="${APP:-lab-new}"
for h in ${HUBS:-$(./lab-hubs.sh)}; do
  ctx="kind-$h"
  case "$cmd" in
    create)
      kubectl --context "$ctx" -n argocd get application lab-app -o json | python3 -c '
import json, sys
a = json.load(sys.stdin)
spec = a["spec"]; spec["destination"]["namespace"] = "lab-new"
print(json.dumps({"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
  "metadata": {"name": "lab-new", "namespace": "argocd",
               "finalizers": ["resources-finalizer.argocd.argoproj.io"],
               "annotations": a["metadata"].get("annotations", {})},
  "spec": spec}))' | kubectl --context "$ctx" apply -f - ;;
    delete) kubectl --context "$ctx" -n argocd delete application lab-new --wait=false ;;
    orphan)
      kubectl --context "$ctx" -n argocd patch application lab-new --type=json -p '[{"op":"remove","path":"/metadata/finalizers"}]'
      kubectl --context "$ctx" -n argocd delete application lab-new --wait=false ;;
    show) ;;
    *) echo "usage: $0 create|delete|orphan|show" >&2; exit 2 ;;
  esac
done
[ "$cmd" = show ] || sleep 2
for h in $(./lab-hubs.sh); do
  kubectl --context "kind-$h" -n argocd get application "$app" -o jsonpath="$h: {.status.sync.status} op={.status.operationState.phase} deleting={.metadata.deletionTimestamp}{'\n'}" 2>/dev/null || echo "$h: (no $app)"
done
kubectl --context kind-spoke -n argocd-coordination get lease "multi-hub-lab.$app" -o json 2>/dev/null | python3 -c '
import json, sys
a = json.load(sys.stdin)["metadata"].get("annotations", {})
def show(v):
    v = json.loads(v)
    return ("present" if v["present"] else "absent") + "@" + v["at"][11:19]
votes = {k.split("/")[1]: show(v) for k, v in a.items() if k.startswith("vote.multihub.argoproj.io/")}
print("votes:", dict(sorted(votes.items())), "| removed:", a.get("multihub.argoproj.io/removed", "-"))' || echo "votes: (no lease)"
echo "spoke $app: $(kubectl --context kind-spoke -n "$app" get cm,deploy --no-headers 2>/dev/null | awk '{print $1}' | tr '\n' ' ')"
