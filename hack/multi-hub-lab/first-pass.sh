#!/usr/bin/env bash
# Times an operation's first pass (C3): starts a manual sync of lab-app on
# one hub, then polls the spoke for ~SECS seconds and prints, with ms
# timestamps (UTC), when
#   - the Lease first mirrors the new operation (its startedAt, running),
#   - the PreSync hook Job for it is created (from the Job's own timestamp),
#   - the mirror first records that hook in its sync result.
# The gap between the last two is the window in which a hub dying leaves a
# created hook unrecorded (whoever resumes re-runs it).
#   ./first-pass.sh hub-a        # SECS=15 by default
set -uo pipefail
cd "$(dirname "$0")"
hub="${1:?hub}"; secs="${SECS:-15}"
before=$(kubectl --context kind-spoke -n lab get jobs -o name | tr '\n' ' ')
./manual-sync.sh "$hub" >/dev/null
echo "$(date -u +%T.%3N) sync requested on $hub"
end=$(( $(date +%s) + secs ))
python3 - "$end" "$before" <<'PY'
import base64, gzip, json, subprocess, sys, time, datetime
end = int(sys.argv[1])
def now(): return datetime.datetime.now(datetime.timezone.utc).strftime("%H:%M:%S.%f")[:-3]
def sh(*a):
    return subprocess.run(a, capture_output=True, text=True).stdout
seen_mirror = seen_job = seen_rec = None
before = set(sys.argv[2].split())
while time.time() < end and not (seen_mirror and seen_job and seen_rec):
    out = sh("kubectl", "--context", "kind-spoke", "-n", "argocd-coordination", "get", "lease", "multi-hub-lab.lab-app", "-o", "json")
    try:
        enc = json.loads(out)["metadata"]["annotations"].get("multihub.argoproj.io/operation")
        head, _, state = gzip.decompress(base64.b64decode(enc)).partition(b"\n")
        h, s = json.loads(head), json.loads(state)
    except Exception:
        h, s = {}, {}
    if h.get("running") and not seen_mirror:
        seen_mirror = now(); print(seen_mirror, "mirror: running, hub=%s startedAt=%s, hook recorded=%s" % (h["hub"], s.get("startedAt"), any(r.get("hookType") for r in (s.get("syncResult") or {}).get("resources") or [])))
    if h.get("running") and not seen_rec and any(r.get("hookType") for r in (s.get("syncResult") or {}).get("resources") or []):
        seen_rec = now(); print(seen_rec, "mirror records the hook")
    if not seen_job:
        new = set(sh("kubectl", "--context", "kind-spoke", "-n", "lab", "get", "jobs", "-o", "name").split()) - before
        if new:
            name = sorted(new)[0].split("/")[1]
            created = sh("kubectl", "--context", "kind-spoke", "-n", "lab", "get", "job", name, "-o", "jsonpath={.metadata.creationTimestamp}")
            seen_job = now(); print(seen_job, "hook job seen:", name, "created", created)
    time.sleep(0.1)
print(now(), "done")
PY
