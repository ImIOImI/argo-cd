#!/usr/bin/env bash
# Kills a hub inside a new operation's first pass (C3): starts a manual sync
# of lab-app on the hub and stops its controller as soon as WHEN happens:
#   mirror  the Lease mirrors the new operation as running (before its hook)
#   job     the PreSync hook Job appears on the spoke (hook not yet recorded)
# Then prints which hub took the operation over, and every hook Job (each
# one is a hook run). Use a long hook (./hook-sleep.sh 120 && ./bump.sh).
#   ./kill-first-pass.sh hub-a mirror
#   ./kill-first-pass.sh hub-a job
set -uo pipefail
cd "$(dirname "$0")"
hub="${1:?hub}"; when="${2:?mirror or job}"
before=$(kubectl --context kind-spoke -n lab get jobs -o name | sort)
./manual-sync.sh "$hub" >/dev/null
echo "$(date -u +%T.%3N) sync requested on $hub"
mirror_running() {
  kubectl --context kind-spoke -n argocd-coordination get lease multi-hub-lab.lab-app -o json | python3 -c '
import base64, gzip, json, sys
enc = json.load(sys.stdin)["metadata"]["annotations"].get("multihub.argoproj.io/operation", "")
h, _, s = gzip.decompress(base64.b64decode(enc)).partition(b"\n")
h, s = json.loads(h), json.loads(s)
hook = any(r.get("hookType") for r in (s.get("syncResult") or {}).get("resources") or [])
sys.exit(0 if h["running"] and h["hub"] == sys.argv[1] else 1)' "$hub" 2>/dev/null
}
new_job() { [ -n "$(comm -13 <(echo "$before") <(kubectl --context kind-spoke -n lab get jobs -o name | sort))" ]; }
end=$(( $(date +%s) + 30 ))
until { [ "$when" = mirror ] && mirror_running; } || { [ "$when" = job ] && new_job; } || [ $(date +%s) -gt "$end" ]; do sleep 0.05; done
echo "$(date -u +%T.%3N) $when seen; stopping $hub"
./controller.sh "$hub" stop
./opstate.sh | grep -E "^mirror|^lease"
end=$(( $(date +%s) + 180 ))
until kubectl --context kind-spoke -n argocd-coordination get lease multi-hub-lab.lab-app -o jsonpath='{.spec.holderIdentity}' | grep -qv "^$hub\$" || [ $(date +%s) -gt "$end" ]; do sleep 2; done
echo "$(date -u +%T) lease holder: $(kubectl --context kind-spoke -n argocd-coordination get lease multi-hub-lab.lab-app -o jsonpath='{.spec.holderIdentity}')"
./opstate.sh
