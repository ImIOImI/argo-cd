#!/usr/bin/env bash
# The C5 hold (override) on lab-app's Lease: revision, who set it and why,
# and the hubs that saw auto-sync off while it existed. Also the pin, and
# each hub's auto-sync setting for lab-app.
set -u
kubectl --context kind-spoke -n argocd-coordination get lease multi-hub-lab.lab-app \
  -o jsonpath='{.metadata.annotations}' 2>/dev/null | python3 -c '
import json, sys
raw = sys.stdin.read().strip()
a = json.loads(raw) if raw else {}
p = "multihub.argoproj.io/"
pin = a.get(p + "pinned-revision", "")
if a.get(p + "override-revision"):
    print("hold", a[p + "override-revision"], "by=" + a.get(p + "override-by", ""), "at=" + a.get(p + "override-at", ""),
          "autosync-off=[" + a.get(p + "override-autosync-off", "") + "]", "|", a.get(p + "override-reason", ""))
else:
    print("hold (none)")
print("pin", pin or "(none)")'
for h in $("$(dirname "$0")"/lab-hubs.sh); do
  kubectl --context "kind-$h" -n argocd get application lab-app -o json | python3 -c '
import json, sys
a = json.load(sys.stdin)
auto = (a["spec"].get("syncPolicy") or {}).get("automated")
s = a.get("status", {})
op = s.get("operationState") or {}
print(sys.argv[1], "auto-sync=" + ("on" if auto is not None and auto.get("enabled", True) else "off"),
      s.get("sync", {}).get("status"), (s.get("sync", {}).get("revision") or "")[:7],
      "last-op=" + str(op.get("phase")), (op.get("syncResult") or {}).get("revision", "")[:7], "op-pending=" + str("operation" in a))' "$h"
done
