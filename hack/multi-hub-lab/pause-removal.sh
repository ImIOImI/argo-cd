#!/usr/bin/env bash
# The C9 pause-and-removal runs: lab-parent (bootstrap/lab-parent.yaml)
# manages lab-child (children/lab-child.yaml) with prune on.
#   ./pause-removal.sh show          # parent and child on each hub, votes, spoke
#   ./pause-removal.sh watch [secs]  # timestamps as lab-child goes, per hub and on the spoke
# The steps themselves are Git commits to those two files.
set -uo pipefail
cd "$(dirname "$0")"
cmd="${1:-show}"
case "$cmd" in
  show)
    for h in $(./lab-hubs.sh); do
      kubectl --context "kind-$h" -n argocd get application lab-parent -o jsonpath="$h lab-parent: {.status.sync.status} rev={.status.sync.revision} pause={.metadata.annotations.multihub\.argoproj\.io/pause} op={.status.operationState.phase}{'\n'}" 2>/dev/null || echo "$h lab-parent: (none)"
      kubectl --context "kind-$h" -n argocd get application lab-child -o jsonpath="$h lab-child:  pause={.metadata.annotations.multihub\.argoproj\.io/pause}{'\n'}" 2>/dev/null
    done
    APP=lab-child ./lifecycle.sh show ;;
  watch)
    max="${2:-300}"; start=$(date +%s); declare -A gone
    echo "watching lab-child from $(date -u +%T)"
    while [ $(( $(date +%s) - start )) -lt "$max" ]; do
      all=1
      for h in $(./lab-hubs.sh); do
        [ -n "${gone[$h]:-}" ] && continue
        if kubectl --context "kind-$h" -n argocd get application lab-child >/dev/null 2>&1; then all=0
        else gone[$h]=1; echo "$(date -u +%T) $h: lab-child gone"; fi
      done
      if [ -z "${gone[spoke]:-}" ]; then
        if ! kubectl --context kind-spoke -n lab-child get cm/lab-config deploy/lab-pause >/dev/null 2>&1; then
          gone[spoke]=1; echo "$(date -u +%T) spoke: lab-child's resources gone"
        else all=0; fi
      fi
      [ "$all" = 1 ] && exit 0
      sleep 1
    done
    echo "$(date -u +%T) still there after ${max}s" ;;
  *) echo "usage: $0 show|watch [secs]" >&2; exit 2 ;;
esac
