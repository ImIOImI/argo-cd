# Multi-source apps: per-source pins, shared refresh, the hooks fix, the rollback override

**Date:** 2026-11-28 · **Fork commits:** `55beb09ea` … `0de755a7a` (5 red → green pairs)
· **Lab image:** `argocd-multihub:8e91851af`

## Why

Troy needs multi-source apps (several Git sources in one Application,
typically a chart and its values joined with a `ref`) to work. Until now:
- the revision pin (C1), shared refresh (C7), the skipped-hooks fix (R4)
  and the rollback override (C5) all skipped them;
- the lock (C2), takeover (C3) and membership already worked for them.

## Summary

The lab app is `lab-ms`: a chart in `ms/chart` and values in `ms/values`,
joined by a `ref` source, on all three hubs with self-heal on.

| | Before (C1, C7, R4, C5 skipping multi-source) | After |
|---|---|---|
| **E2**: one values commit | **3 syncs, the hook twice**, one hub syncing an **older** revision (partial) | **1 full sync, 1 hook**; one hub adopted the per-source pin |
| **E5**: rollback on hub-b, self-heal on hub-a and hub-c | (C5 skipped multi-source; by design a rollback would be reverted, as in single-source E5) | **held** through a 3-minute watch (generation 3), all hubs OutOfSync, override at both sources' revisions; cleared by a sync to the targets on hub-a (back to generation 5) |
| Shared refresh, the R4 fix | not applied | applied (unit-tested; not separately measured live) |

## What was built

1. **Per-source pins** (`controller/multihub/pins.go`):
   - `AgreeRevisions` stores one `{revision, commitTime, by, at}` per source
     in `multihub.argoproj.io/pinned-revisions`.
   - Each source moves only to a strictly later commit, independently of
     the others.
   - A hub whose compared set differs from the pinned set compares again at
     the pinned set. If a hub is ahead on one source and behind on another,
     each source keeps its newest commit.
   - A different number of sources re-pins.
2. **Pins in the refresh** (`multihubPinRevisions`):
   - Applies when every source is Git (no Helm-repository or OCI source).
   - Each revision's commit time is looked up in **that source's** repo.
   - The refresh then compares again at the pinned set if needed.
3. **Shared refresh:**
   - A multi-source Git app is shareable.
   - Its refresh is recorded at the joined revisions.
   - A periodic refresh skips only when the record is at the per-source
     pins.
4. **R4 fix:**
   - The re-check takes one revision per source and compares against the
     last synced revisions (the spoke's, across hubs).
   - It now **steps in only on the R4 signature**: the revisions recorded
     as compared before this refresh equal the desired ones, i.e. "no
     changes" came from comparing desired with itself.
   - The full suite caught the need for that. Upstream's
     `TestAutoSyncMultiSourceWithoutSelfHeal/ClusterObjectChangeWithDifferingOpRevisionAndNoNewCommitsShouldNotTriggerAutoSync`
     failed when the re-check also overrode a "no changes" verdict that
     didn't come from R4.
5. **Rollback override:**
   - Multi-source operations are classified per source. If the revisions
     aren't all each source's `targetRevision` (a rollback), the override
     is recorded at the joined revisions.
   - No revisions, or all the targets, clears it.

## TDD record

All pairs were proven with `hack/tdd/red-green.sh`, and the proof is in each
green commit's message.

| # | Red | Green | What |
|---|---|---|---|
| 1 | `55beb09ea` | `7c4b0dc27` | `AgreeRevisions` / `CurrentPins` (red tests first panicked on an index; guarded before committing) |
| 2 | `de54ad472` | `e9650a729` | per-source pins in the refresh; per-repo commit-time lookup (the single-source lookup now delegates to it) |
| 3 | `553324fbf` | `246c8a3c3` | shared refresh for multi-source apps |
| 4 | `a5482549e` | `cf5563fa9` | the R4 re-check for multi-source apps, limited to the R4 signature |
| 5 | `01ee102c9` | `0de755a7a` | the rollback override for multi-source apps |

`go test ./controller/...` passes at `0de755a7a`.

## How it was run

Lab scripts are in `hack/multi-hub-lab/` and were run from that directory, on
three hubs.

| Step | Command | Script (pinned) |
|---|---|---|
| Create lab-ms on every hub | `./ms-app.sh` | [`ms-app.sh` @ 700e42bf6](https://github.com/ImIOImI/argo-cd/blob/700e42bf6/hack/multi-hub-lab/ms-app.sh), [`ms/` @ 75b0ef96e](https://github.com/ImIOImI/argo-cd/tree/75b0ef96e/hack/multi-hub-lab/ms) |
| A values-only commit | `./bump-ms.sh` | [`bump-ms.sh` @ c14cac062](https://github.com/ImIOImI/argo-cd/blob/c14cac062/hack/multi-hub-lab/bump-ms.sh) |
| E2 counts: `Initialized new operation` for lab-ms per hub (full/partial) and hook Jobs in `lab-ms`, 8 min after the commit | `kubectl logs` + a one-off filter (in each data file's header line) | |
| E5: roll hub-b back; watch 3 min; clear with a user sync on hub-a; hub-b's self-heal back on | `APP=lab-ms ./rollback.sh hub-b 0`, a `kubectl` watch loop, `kubectl patch application lab-ms` (operation), `HUBS=hub-b ./selfheal.sh on` | [`rollback.sh` @ 8e91851af](https://github.com/ImIOImI/argo-cd/blob/8e91851af/hack/multi-hub-lab/rollback.sh), [`selfheal.sh` @ 01750a440](https://github.com/ImIOImI/argo-cd/blob/01750a440/hack/multi-hub-lab/selfheal.sh) |

Raw data: [data/2026-11-28-multi-source](data/2026-11-28-multi-source).

**A lab mistake, recorded:**
- `ms-app.sh` first set `manifest-generate-paths: .`, which only covers the
  chart path.
- A values-only commit was then judged to change nothing. Every hub
  reported **Synced at the new commit while the spoke kept the old
  values** (`e2-misconfigured-annotation.txt`).
- Fixed in 700e42bf6 by listing the values path too
  (`.;/hack/multi-hub-lab/ms/values`). After that, the pending change
  applied.
- That is upstream behavior with a misconfigured annotation, not a fork
  bug. But it's a trap for anyone writing multi-source apps: the
  annotation must cover every source path.

---

## R1. E2 before and after

Before (`e2-baseline.txt`, image `130512888`, the fork before this work):

```
hub-b 18:25:40 rev d98e396 full
hub-a 18:26:10 rev 700e42b PARTIAL     <- an older revision
hub-c 18:26:20 rev d98e396 full        <- the hook ran a second time
hook jobs: 2
```

After (`e2-per-source-pins.txt`, image `e9650a729`):

```
hub-a 18:48:26 rev ab8bcc1 full
hook jobs: 1 ; spoke generation 4 ; hub-b pin adopted: 1
```

## R2. E5: the rollback holds

```
19:24:04 rolled hub-b back to history id 0 (d98e396, generation 3)
19:24:09 hub-a OutOfSync, hub-b OutOfSync (by lab-rollback), hub-c OutOfSync; spoke generation=3
         override=d98e396…,d98e396…
(unchanged for the rest of the 3 minutes)
=== clear: user sync to the targetRevisions on hub-a
spoke generation=5 override=(none)
```

## Notes and gaps

- **Multi-source hook names have no commit hash**
  (`lab-ms-presync--presync-<startedAt>`). gitops-engine's hook-naming uses
  the single revision. Takeover (C3) still adopts a running hook by name,
  because `startedAt` is mirrored. Two different commits started in the
  same second would collide, which is unlikely.
- **Not measured live:** shared refresh and the R4 fix for multi-source
  apps (unit-tested only).
- **Mixed apps** (Git sources plus a Helm-repository or OCI source) still
  get no pin, sharing, R4 re-check or override, because there's no commit
  time to order the chart's version by.
