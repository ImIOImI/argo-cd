#!/usr/bin/env bash
# The C9 demo, on lab-app: give chosen hubs a different definition, pause
# it, drift it on the spoke, and show what each hub decides.
#   HUBS=hub-a ./definition.sh revision <rev>   # that hub's lab-app reads <rev>
#   ./definition.sh reset                       # every hub back to spike/multi-hub, unpaused
#   HUBS="hub-a hub-b" ./definition.sh pause all|<hub ids>
#   ./definition.sh drift                       # edit lab-config on the spoke
#   ./definition.sh show
# The definition is patched with kubectl on each hub, standing in for hubs
# that render different Git; in real use the pause annotation is in Git.
set -uo pipefail
cd "$(dirname "$0")"
cmd="${1:?usage: $0 revision|reset|pause|drift|show}"
case "$cmd" in
  revision|pause)
    for h in ${HUBS:?set HUBS}; do
      if [ "$cmd" = revision ]; then
        kubectl --context "kind-$h" -n argocd patch application lab-app --type=merge -p "{\"spec\":{\"source\":{\"targetRevision\":\"${2:?rev}\"}}}" >/dev/null
      else
        kubectl --context "kind-$h" -n argocd annotate application lab-app "multihub.argoproj.io/pause=${2:?all or hub ids}" --overwrite >/dev/null
      fi
      echo "$h: $cmd ${2}"
    done ;;
  reset)
    for h in $(./lab-hubs.sh); do
      kubectl --context "kind-$h" -n argocd patch application lab-app --type=merge -p '{"spec":{"source":{"targetRevision":"spike/multi-hub"}}}' >/dev/null
      kubectl --context "kind-$h" -n argocd annotate application lab-app multihub.argoproj.io/pause- >/dev/null 2>&1
    done; echo "reset on every hub" ;;
  drift)
    kubectl --context kind-spoke -n lab patch configmap lab-config --type=merge -p '{"data":{"generation":"drifted"}}' >/dev/null
    echo "drifted lab-config at $(date -u +%T)" ;;
  show) ;;
  *) echo "usage: $0 revision|reset|pause|drift|show" >&2; exit 2 ;;
esac
[ "$cmd" = show ] || exit 0
for h in $(./lab-hubs.sh); do
  ctx="kind-$h"
  st=$(kubectl --context "$ctx" -n argocd get application lab-app -o jsonpath='{.spec.source.targetRevision} pause={.metadata.annotations.multihub\.argoproj\.io/pause} {.status.sync.status}')
  ev=$(kubectl --context "$ctx" -n argocd get events --field-selector involvedObject.name=lab-app,reason=MultihubLifecycleWaiting --sort-by=.lastTimestamp -o jsonpath='{range .items[*]}{.lastTimestamp} {.message}{"\n"}{end}' 2>/dev/null | tail -1)
  echo "$h: $st"
  [ -n "$ev" ] && echo "    last wait event: ${ev:11:9}${ev:20}"
done
kubectl --context kind-spoke -n argocd-coordination get lease multi-hub-lab.lab-app -o json | python3 -c '
import json, sys
a = json.load(sys.stdin)["metadata"].get("annotations", {})
out = {}
for k, v in sorted(a.items()):
    if k.startswith("vote.multihub.argoproj.io/"):
        v = json.loads(v)
        out[k.split("/")[1]] = (v.get("fingerprint", "")[:8] if v["present"] else "absent") + "@" + v["at"][11:19]
print("votes:", out)'
echo "spoke lab-config generation: $(kubectl --context kind-spoke -n lab get cm lab-config -o jsonpath='{.data.generation}')"
