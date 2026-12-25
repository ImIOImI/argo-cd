# C8: an app's arrival and removal need a quorum of hubs

**Date:** 2026-11-29 · **Fork commits:** `db59c3529` … `fd6dbda12` (8 red → green pairs)
· **Lab images:** `argocd-multihub:81af28bfd` (stages 1–4), `argocd-multihub:13a262c13` (stage 5)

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

## Stage 5: re-adding, no-cascade deletes, the re-check, visibility

Built test-first (5 more red → green pairs), then run live on build
`13a262c13`:

| Step | Result |
|---|---|
| `lab-new` **re-added** on hub-a and hub-b while a removal was recorded | both votes re-dated (absent → present) after the removal, so a quorum saw it again: **record cleared**, synced |
| **deleted without cascade** on hub-a | the Application vanished at once; hub-a's **absent vote landed 1s later** (informer delete) |
| then deleted with cascade on hub-b | absent quorum (hub-a's no-cascade vote counted): removal recorded, resources deleted |
| **`lab-git` added through Git** (a file in `bootstrap/`, picked up by `lab-root`) | hub-b's periodic root refresh found it first (02:07:40). hub-a, whose last periodic refresh at 02:07:25 had missed the commit, ran a force-resolve re-check at 02:07:44, about 70s before its next periodic one. **All three voted present within 3s** (02:07:43–45). |
| `lab-git` deleted on all hubs before the roots had the removing commit | `lab-root` (self-heal) recreated it from the old revision, and that **counted as a re-add**: votes went present again, record cleared. After the roots moved to the new commit, deleting again removed it for good. |

Cost of the re-check: hub-a ran 4 force-resolve refreshes of `lab-root`
(about 0.5s each) on the 1, 1, 2s backoff while the hubs disagreed, then
stopped once they agreed.

What was added:

- **Re-adding:** `PresentSince` counts active hubs whose present vote is
  dated after the removal. At a quorum, `ClearRemoved` deletes that record,
  never a newer one. Votes are re-dated only when they change, so presence
  from before the removal doesn't count.
- **No-cascade deletes:** the app informer's delete handler casts absent
  (`multihubOnAppDeleted`, in a goroutine with a 30s timeout).
- **Re-check:** `OnLeaseChange` hooks every Lease informer. When another
  hub's vote disagrees with whether this hub has the app,
  `multihubOnVotes` re-runs the app's generator after
  `FibonacciDelay(step, refreshPeriod)`:
  - the owning ApplicationSet (its refresh annotation);
  - otherwise the parent app from the tracking annotation, with a force
    resolve, plus the app itself;
  - with no local copy, every ApplicationSet and every parent app.

  It reads the votes again after each run and keeps backing off while they
  disagree. Agreement resets the backoff. There is at most one pending
  re-check per app.
- **Visibility:** waiting is a Normal `MultihubLifecycleWaiting` Event on
  the app, raised once per change of the reason (which carries the counts).
  It's also logged at info level when the reason changes (debug for
  repeats) and counted under path `lifecycle`.

| Red | Green | What |
|---|---|---|
| `1d3de7666` | `ad70f30a8` | re-adding clears the removal record (`ClearRemoved`, `PresentSince`) |
| `4a57dee21` | `f6125e455` | a no-cascade delete votes absent |
| `e8526bdd1` | `c8b341abf` | the `MultihubLifecycleWaiting` Event, deduplicated |
| `21815ea6a` | `10edf0633` | `OnLeaseChange`, `FibonacciDelay` |
| `921cc8253` | `fd6dbda12` | the vote-change re-check of the generator, with backoff |

`go test ./controller/...` passes at `fd6dbda12`; the multihub tests also
pass under `-race`.

Stage 5 commands (from `hack/multi-hub-lab/`, with
[`lifecycle.sh` @ 13a262c13](https://github.com/ImIOImI/argo-cd/blob/13a262c13/hack/multi-hub-lab/lifecycle.sh)):

- `HUBS="hub-a hub-b" ./lifecycle.sh create`, 120s, then `show`.
- `HUBS=hub-a ./lifecycle.sh orphan`, 10s, then `show`.
- `HUBS=hub-b ./lifecycle.sh delete`, 60s, then `show`.
- Commit [`c905a24b6`](https://github.com/ImIOImI/argo-cd/blob/c905a24b6/hack/multi-hub-lab/bootstrap/lab-git.yaml)
  added `bootstrap/lab-git.yaml`, then `APP=lab-git ./lifecycle.sh show`
  every 5s. The `lab-root` refresh reasons are from the controller logs.
- Clean-up: `b3bc60fdc` removed the file, the roots were hard-refreshed,
  then `lab-git` was deleted on every hub.

Raw data: `readd.txt`, `git-add.txt`, `git-add-root-refreshes.txt` in
[data/2026-11-29-c8-lifecycle](data/2026-11-29-c8-lifecycle).

## Gaps

1. **Definition changes** (fingerprint votes) are recorded but not
   compared. That's C9. *Built the same day: see
   [2026-11-29-c9-divergence.md](2026-11-29-c9-divergence.md).*
2. **Pruning through Git isn't exercised here.** The lab's root has
   `prune: false`, so removing an app from Git never deletes it. Removal was
   tested by deleting Applications directly. An ApplicationSet that deletes
   its apps goes through the same deletion path, but that hasn't been run.
   *Pruning through Git was run in the C9 follow-up, with a parent app that
   prunes (`lab-parent`): see
   [2026-11-29-c9-pause-behaviours.md](2026-11-29-c9-pause-behaviours.md).
   An ApplicationSet still hasn't been.*
3. **The re-check is per app, not per generator.** If many apps disagree at
   once (a large ApplicationSet change seen by one hub first), each app
   schedules its own re-check of the same generator. Refreshes of the same
   ApplicationSet collapse into one annotation, but parent-app refreshes
   are queued per app. They're deduplicated by the refresh queue, so this
   is cheap, but it hasn't been measured at scale.
4. **A hub that stays down keeps its last vote.** Votes count only for
   active members, so a dead hub is "not agreeing" (by design: no quorum,
   no change). Removing it from the membership or `forgetAfter` is how it
   stops counting.
