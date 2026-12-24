#!/usr/bin/env bash
# Each hub's HubMembership status: the kubectl columns, the Valid condition
# and the views (spokes grouped by what this hub sees on them).
#   ./membership-status.sh
set -uo pipefail
cd "$(dirname "$0")"
echo "at $(date -u +%T)"
for h in $(./lab-hubs.sh); do
  echo "== $h"
  kubectl --context "kind-$h" -n argocd get hubmembership default --no-headers \
    -o custom-columns=THIS-HUB:.status.hub.id,STATE:.status.hub.state,MEMBERS:.status.activeMembers,QUORUM:.status.quorum,GEN:.status.observedGeneration
  kubectl --context "kind-$h" -n argocd get hubmembership default -o json | python3 -c '
import json, sys
s = json.load(sys.stdin).get("status", {})
for c in s.get("conditions", []):
    print("  %s=%s %s %s %s" % (c["type"], c["status"], c.get("reason", ""), c.get("lastTransitionTime", ""), c.get("message", "")))
for v in s.get("views", []):
    print("  view: spokes=%s active=%s watching=%s silent=%s quorum=%s%s" % (
        ",".join(x.replace("https://", "") for x in v["spokes"]), v.get("active", []), v.get("watching", []),
        v.get("silent", []), v["quorum"], " error=" + v["error"] if v.get("error") else ""))'
done
