# C3: a hub dying in an operation's first pass no longer strands it

**Date:** 2026-12-24 · **Fork commits:** `3509007cd` → `0895fe7d9` (1 red → green pair) · **Lab image:** `argocd-multihub:b1e166c6f`

## Summary

Found in the C9 follow-up (run 3a, 2026-11-29): hub-a died 1–2s into a
new operation, after creating its PreSync hook. The operation mirror was
written only **after** each sync pass, so the Lease still mirrored hub-a's
previous, finished operation. No hub had anything to claim, and the
operation waited for hub-a to come back.

**Fix:** a new operation is mirrored as soon as it is recorded, before its
first pass runs anything. A hub dying inside that pass now leaves a running
mirror, and another hub takes over at lease expiry.

**Accepted and documented** (Troy's choice): a hook created in that first
pass but not yet recorded is still run again by whoever resumes. The sync
engine treats a hook without a result entry as pending, and with
`BeforeHookCreation` it deletes the existing Job, even a running one, and
creates it again (`gitops-engine/pkg/sync/sync_task.go:139`). Stock Argo
CD does the same when one controller crashes there. It also explains the
second hook run seen in run 3a, whose cause had been left open.

| Run | Result |
|---|---|
| First-pass timing, 6 runs (5s hook) | The mirror showed the new operation as running **0.2–0.3s** after the sync request, before the hook Job existed. The hook Job appeared about 1s in, and the mirror recorded it **1.2–1.5s after the Job appeared** (runs 4–6, polling every 0.1s). That 1.2–1.5s is the remaining re-run window. |
| K1: hub-a stopped as soon as the mirror showed its operation (120s hook) | The stop took effect 2s later, after hub-a had created the hook Job (14:19:54) but before it recorded it. **hub-b took the operation over at 14:20:54**, 1s after hub-a's lease expired (before the fix: no takeover). hub-b found the hook unrecorded, deleted the running Job ("waiting for deletion of hook …") and created it again at 14:21:29. It completed at 14:23:46 and the operation succeeded at 14:23:54. **The hook ran twice; the first run was killed.** |
| hub-a restarted | It showed hub-b's result (Succeeded, "taken over from hub-a") and created no third Job. |

A kill *before* the hook is created couldn't be staged: `controller.sh stop`
takes about 2s to take effect, and the hook comes about 1s after the sync
starts. That case is covered by the unit test (the mirror exists when the
first pass starts) and by the existing C3 tests of a takeover resuming from
a mirror.

## What was built

`processRequestedAppOperation` now calls `multihubMirror` for a new
operation right after `setOperationState`, with the lease generation, before
`SyncAppState`. That's one extra Lease write per new operation. Resumed
operations and retries are unchanged: they were already mirrored after
their previous pass.

## TDD record

| Red | Green | What | Red failures |
|---|---|---|---|
| `3509007cd` | `0895fe7d9` | the mirror exists, running, with the operation's `startedAt`, when the first pass starts (a spy on `SyncAppState`) | 1 |

`go test ./controller/...` passes. The multihub tests in `./controller/`
and `./controller/multihub/` pass under `-race`.

## How it was run

From `hack/multi-hub-lab/`:
- [`first-pass.sh` @ 85150b94c](https://github.com/ImIOImI/argo-cd/blob/85150b94c/hack/multi-hub-lab/first-pass.sh)
  for runs 4–6. Runs 1–3 used the version @ b1e166c6f, which listed existing
  Jobs after requesting the sync and so missed the new hook Job twice;
  their mirror timings are kept in the data file.
- [`kill-first-pass.sh` @ b8460c01b](https://github.com/ImIOImI/argo-cd/blob/b8460c01b/hack/multi-hub-lab/kill-first-pass.sh)
  for K1;
- `hook-sleep.sh`, `bump.sh`, `controller.sh` and `opstate.sh` from earlier
  notes.

Steps:
1. `./deploy-fork.sh`, then a hard refresh of `lab-app` on every hub, then
   2 minutes for the repo-servers to re-clone.
2. `./first-pass.sh hub-a` six times, each after the previous operation
   finished.
3. `./hook-sleep.sh 120 && ./bump.sh`, then waited for that sync.
4. `./kill-first-pass.sh hub-a mirror`. After hub-b finished: `./opstate.sh`,
   the hook Job and its pod, and hub-b's log lines naming the Job. Then
   `./controller.sh hub-a start` and `./opstate.sh`.
5. `./hook-sleep.sh 5 && ./bump.sh`, then waited until all 14 apps were
   Synced on every hub.

Raw data: [data/2026-12-24-c3-first-pass-mirror](data/2026-12-24-c3-first-pass-mirror).

## Gaps

1. **The hook re-run window remains:** about 1.2–1.5s per new operation
   with a hook, in this lab. Closing it needs the sync engine to record a
   hook as started before (or as) it creates it, or to adopt a live hook of
   the same attempt on resume. Since a retry keeps the same `startedAt`
   and deliberately runs its hooks again, adoption needs an attempt marker.
   This is an upstream gitops-engine gap, not filed yet.
2. **The same window exists between passes**, for hooks created in later
   waves or phases (PostSync, for example): each is recorded only at the
   end of the pass that created it.
