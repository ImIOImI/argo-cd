# C9: hubs that disagree on an app's definition pause, and the pause annotation

**Date:** 2026-11-29 · **Fork commits:** `613865cfc` … `1ae754c50` (3 red → green pairs)
· **Lab image:** `argocd-multihub:4f6335c98`

## Summary

C8 made an app wait until a quorum of hubs *sees* it. C9 makes it wait
until a quorum sees **the same thing**. Two design choices settled with
Troy before building:
- **Deliberate pauses** are an annotation on the Application in Git:
  `multihub.argoproj.io/pause: all` or a list of hub ids.
- **Paused blocks everything:** auto-sync, self-heal and manual syncs.

Live on three hubs (quorum 2), on `lab-app`, with one hub's copy given a
different `targetRevision` to stand in for a hub that renders different Git:

| Run | Definitions | Result |
|---|---|---|
| 1 | hub-a reads the commit SHA; hub-b and hub-c read the branch | **hub-a paused**: "outvoted: 2 of 3 counted hubs (quorum 2) have a different definition of this app (hub-b, hub-c differ on source.targetRevision)". A drift on the spoke was **self-healed by hub-b 16s later**. |
| 2 | three different revisions | **every hub paused**: "the hubs disagree on this app's definition and no definition has a quorum (3 counted hubs, quorum 2): …". The drift **stayed for 60s**. After a reset, the hubs agreed and **hub-a healed it within 1s**. |
| 3 | all agree; `pause: all` on every copy | no hub healed a drift for 60s. A **manual sync was refused**: "Operation not started: paused on every hub by the multihub.argoproj.io/pause annotation". After unpausing, it healed. |

## What was built

- **Definition votes:**
  - `multihubDefinition` hashes each definition field: source fields one
    level deep (`source.repoURL`, `source.targetRevision`,
    `sources[1].path`, …), `destination.server`, `destination.namespace`,
    `project`, sync options, managed-namespace metadata and
    ignoreDifferences.
  - A present vote carries the fingerprint and these hashes
    (`CastPresent`, rewritten only on a change).
  - Empty fields are left out; `DifferingFields` also reports a field that
    only one side has.
- **Tally:**
  - `TallyDefinitions` groups the **counted** hubs (active members not
    named in the pause annotation) by fingerprint. The quorum is of the
    counted hubs.
  - `Agreed`, `Winner` and `Group` read the result.
- **Gate** (`multihubLifecycleGate`, used by auto-sync and by new
  operations): it counts this hub with its current definition, then:
  - its definition has a quorum: sync;
  - another definition has a quorum: "outvoted";
  - some hubs differ but nothing has a quorum: "no definition has a
    quorum";
  - otherwise: "waiting for a quorum of hubs to see this app" (C8).

  Each message names the hubs and the differing fields. It's shown as the
  C8 `MultihubLifecycleWaiting` Event, once per change.
- **Pause annotation:**
  - Checked first, so it applies whenever multihub is on, even to apps on
    the hub's own cluster.
  - A listed hub's vote doesn't count, so pausing the odd hub lets the
    others' definition win. With two hubs, pausing one leaves the other
    agreeing with itself (quorum 1).
- **Re-check:** a fingerprint mismatch also triggers C8's vote-change
  re-check of the generator.

Documented in `controller/multihub/README.md` ("Pausing an app").

## TDD record

| Red | Green | What | Red failures |
|---|---|---|---|
| `613865cfc` | `67942ac65` | definition votes, `TallyDefinitions`, `DifferingFields`, `CastPresent` | 5 |
| `ffea64f20` | `6365822fb` | divergence and outvoted pauses, split without a quorum, the pause annotation (all / this hub / another hub's vote not counted / manual sync refused), re-check on a mismatch | 9 |
| `78b886a02` | `1ae754c50` | message wording ("hub-a differs on …") | 1 |

A test was changed after its red commit, as recorded in `6365822fb`'s
message. The fake app has no `targetRevision`, and empty fields are left
out, so two assertions name `source.repoURL` instead.

`go test ./controller/...` passes; the multihub tests also pass under
`-race`.

## How it was run

Lab scripts are in `hack/multi-hub-lab/` and were run from that directory,
with [`definition.sh` @ 4f6335c98](https://github.com/ImIOImI/argo-cd/blob/4f6335c98/hack/multi-hub-lab/definition.sh).

1. **Outvoted:**
   - `HUBS=hub-a ./definition.sh revision <the branch's commit SHA>`;
   - 30s, then `./definition.sh drift`;
   - 30s, then `./definition.sh show` and each hub's last operation.
2. **Split:**
   - `HUBS=hub-b ./definition.sh revision HEAD`;
   - 30s, then `drift`;
   - 60s, then `show`;
   - `./definition.sh reset`;
   - 45s, then `show`.
3. **Pause:**
   - `HUBS="hub-a hub-b hub-c" ./definition.sh pause all`;
   - 20s, then `drift`;
   - 60s, then `show`;
   - a manual sync on hub-b (an `operation` patch);
   - `reset`;
   - 45s, then `show`.

Raw data: [data/2026-11-29-c9-divergence](data/2026-11-29-c9-divergence).

**Caveat on run 2:** `HEAD` is the fork's default branch, which has no
`hack/multi-hub-lab/app`, so hub-b's copy couldn't render at all
(`ComparisonError: app path does not exist`). It still had a third
fingerprint and the split behaved as designed. But hub-b was broken, not
merely different, so it raised no Event of its own. A separate check with
every hub on `HEAD` failed the same way on all three; that comes from the
repo layout, not the fork.

## Gaps

1. **A pause doesn't stop removal.** Deleting a paused app still goes
   through the C8 removal gate. Blocking it would leave a finalizer that
   can't be cleared from Git, because the annotation is on the app being
   removed. A pause on a removed app would need its own escape, so for
   now pausing doesn't cover removal. *Settled in
   [2026-11-29-c9-pause-behaviours.md](2026-11-29-c9-pause-behaviours.md):
   to hold back a removal, pause the parent, which prunes nothing while
   paused (verified live).*
2. **The pause takes effect as each hub refreshes** the app's definition:
   seconds with an ApplicationSet or root app re-check, otherwise the next
   refresh. Hubs that haven't seen it yet keep their normal behavior, which
   is only ever less conservative for those few seconds.
3. **Votes on hubs that share refreshes (C7) are re-cast only on a full
   refresh.** A hub that skips a periodic refresh doesn't refresh its vote.
   A definition change is a spec change, which always forces a refresh, so
   a stale vote can only lag on fields that aren't in the definition (none
   today).
4. **Auto-sync on/off isn't part of the definition.** A hub with auto-sync
   off simply doesn't sync. If that should count as divergence, it would go
   into `multihubDefinitionOf`.
