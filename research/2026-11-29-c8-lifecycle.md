# C8: an app's arrival and removal need a quorum of hubs

**Date:** 2026-11-29 · **Fork commits:** `db59c3529` … `e2ba05ce1` (3 red → green pairs)
· **Lab image:** `argocd-multihub:81af28bfd`

## Summary

This implements the principle from the proposal's "Membership and voting":
**slow and accurate over fast and wrong.** With a `HubMembership` declared,
a change to what's deployed proceeds only once a quorum of active hubs sees
it (unanimous with 1–2 hubs, a majority with 3 or more). Until then the
status quo holds.

Live on three hubs (quorum 2), with the test app `lab-new` created or
deleted on chosen hubs only:

| Step | Result |
|---|---|
| `lab-new` on **hub-a only** | **nothing deployed**; hub-a: "waiting for a quorum of hubs to see this app: 1 of 3 active hubs (quorum 2) see it" |
| also on **hub-b** | votes 2 of 3 present, so hub-b synced it (ConfigMap and Deployment on the spoke) |
| **deleted on hub-a only** | **nothing deleted**; hub-a kept the finalizer: "waiting for a quorum of hubs to agree this app is gone: 1 of 3 … see it removed" |
| also **deleted on hub-b** | 2 of 3 absent, so the removal was recorded by hub-b and the resources were deleted |
| **created on hub-c afterwards** | **not redeployed**: "a quorum of hubs removed this app (recorded by hub-b at …)" |

## What was built

- **Votes** (`controller/multihub/votes.go`):
  - `vote.multihub.argoproj.io/<hub>` holds `{present, fingerprint, at}` on
    the app's Lease, rewritten only on change.
  - `multihub.argoproj.io/removed` holds `{by, at}`.
  - `TallyVotes` counts active members only; an active member with no vote
    is silent.
- **Present votes:** cast in the refresh loop, before auto-sync, with the
  app's definition fingerprint (which C9 will compare). Not cast for apps
  being deleted.
- **Appearance gate** (`multihubLifecycleGate`, checked by auto-sync and by
  new operations):
  - A quorum of present votes is required, and there must be no removal
    record.
  - The membership is resolved against the destination's hub records, and
    the votes are read through the API, since this gates a deployment.
- **Removal gate** (`multihubRemovalGate`, at the top of
  `finalizeApplicationDeletion`, before PreDelete hooks or any deletion):
  - It records an absent vote, then waits (the finalizer stays) until a
    quorum votes absent.
  - The first hub to see the quorum records the removal; a recorded
    removal proceeds.
- **Scope:** only with a declared `HubMembership`, and only for apps whose
  destination isn't the hub's own cluster.

## TDD record

| Red | Green | What | Red failures |
|---|---|---|---|
| `db59c3529` | `dacdd68db` | votes, the removal record, `TallyVotes` | 4 |
| `33915b481` | `6b4454797` | present votes; appearance gate for auto-sync and user syncs; removed apps never sync | 4 |
| `f58410c4b` | `e2ba05ce1` | removal gate: waits, proceeds with a quorum (recording it), proceeds once recorded; no present vote while deleting | 3 |

`go test ./controller/...` passes at `e2ba05ce1`.

## How it was run

Lab scripts are in `hack/multi-hub-lab/` and were run from that directory.
Three hubs, all `role=hub`, active by selector (quorum 2).

| Step | Command | Script (pinned) |
|---|---|---|
| Deploy | `./deploy-fork.sh` | [`deploy-fork.sh` @ 188f7a822](https://github.com/ImIOImI/argo-cd/blob/188f7a822/hack/multi-hub-lab/deploy-fork.sh) |
| Appearance | `HUBS=hub-a ./lifecycle.sh create`, 90s, `./lifecycle.sh show` + hub-a's log line; `HUBS=hub-b ./lifecycle.sh create`, 120s, `show` | [`lifecycle.sh` @ 81af28bfd](https://github.com/ImIOImI/argo-cd/blob/81af28bfd/hack/multi-hub-lab/lifecycle.sh) |
| Removal | `HUBS=hub-a ./lifecycle.sh delete`, 90s, `show` + log line; `HUBS=hub-b ./lifecycle.sh delete`, 120s, `show`; `HUBS=hub-c ./lifecycle.sh create`, 120s, `show` + hub-c's log line | as above |
| Clean-up | `HUBS=hub-c ./lifecycle.sh delete` | as above |

Raw data: [data/2026-11-29-c8-lifecycle](data/2026-11-29-c8-lifecycle).
The first `show` in `appear.txt` prints a traceback because it ran before
`lab-new`'s Lease existed. It's cosmetic.

## Gaps (stage 5 and beyond)

1. **The removal record is permanent.** Re-adding an app with the same name
   later (deliberately, in Git) would never sync. Fix: clear it when a
   quorum votes present **after** the removal.
2. **Deleting an app without cascade** (no resources finalizer) removes the
   Application at once, so the hub never casts an absent vote and its old
   "present" vote stays. That blocks a unanimous removal on the other hubs.
   Fix: cast absent on the app informer's delete event.
3. **The vote-change re-check with Fibonacci backoff** (from the design)
   isn't built. Hubs notice the other hubs' votes on their next periodic
   pass, which is minutes, not seconds.
4. **Waiting is only logged:**
   - auto-sync logs at info, every pass;
   - removal logs at info.

   It should be a condition or Event on the app, once per change, so the UI
   shows why an app isn't deploying or being removed.
5. **Definition changes** (fingerprint votes) are recorded but not yet
   compared. That's C9.
