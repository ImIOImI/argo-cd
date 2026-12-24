# C9 follow-up: how a pause interacts with removal, takeover and dry-runs

**Date:** 2026-11-29 · **Fork commits:** `5c76f52b8` (pinning tests), then
`5db332146` … `437ecf691` (3 red → green pairs) · **Lab image:**
`argocd-multihub:f236e4a85`

## Summary

Troy asked what happens to an app that is paused when it is removed from
Git, and then asked to settle every behavior around the pause. Two
choices were made before building:
- **Takeover:** only a hub that may sync the app takes over another hub's
  orphaned operation. With `pause: all`, another hub still finishes it.
- **Dry-runs** run while paused.

Two smaller fixes were made without a decision: `all` is now matched in
any case, and a pause naming an unknown hub raises a Warning.

| Behavior | How it's settled |
|---|---|
| Paused app removed from Git | **Removed.** A pause blocks operations, not deletion. A hub named in the pause still counts toward the removal quorum, both its absent vote and its present one. Live: removed from every hub and the spoke within 2s of the parent's refresh. |
| Parent paused, child removed from Git | **Held.** The parent can't sync, so it prunes nothing. Live: the child stayed for 200s (over two refresh periods); after unpausing the parent it was gone in 6s. This is how to hold back a removal. |
| Re-added while paused on every hub | The removal record stays until the pause is lifted; then the next check clears it and the app syncs. |
| Paused hub's refreshes and votes | It keeps refreshing, showing status and voting. It just starts nothing. |
| Running operation when paused | Finishes. |
| Hub dies mid-sync | **New:** a hub named in the pause, or outvoted, doesn't take over (it would finish with its own copy of the app). A hub that may sync does. With `pause: all`, any member takes over. Live: hub-b (named) declined and hub-c took over in the same second, adopting the running hook. |
| Dry-run while paused or outvoted | **New:** runs (it changes nothing). A real sync is still refused. A watching hub still starts nothing, dry-runs included. |
| `ALL`, `All` | **New:** same as `all` (before: read as a hub id, pausing nothing). |
| A pause naming an unknown hub | **New:** a `MultihubPauseUnknownHub` Warning and a warn log, once per change. Live: on all three hubs within a second of the refresh. |
| Pause annotation with multihub off | Ignored. |
| Pause and the definition | Not part of it: adding a pause never causes a disagreement. |

## What was built

- `multihubLifecycleGate` is split. The pause checks stay in the gate, and
  the rest becomes `multihubAgreementGate`: presence, removal and
  definition agreement, not counting paused hubs.
- `multihubMayTakeOver` is the gate without `pause: all`. A hub named in
  the pause, or outvoted, gets false.
- The takeover check reads the votes (a Lease GET), so it runs inside the
  claim: `Coordinator.ClaimOrphanIf(…, allow)` asks only once there's an
  orphan to claim, not on every refresh. A declined claim logs at info
  with the reason.
- `processRequestedAppOperation` skips the lifecycle gate for a dry-run
  (`multihubMayStart` still applies).
- `multihubPause` matches `all` with `strings.EqualFold`.
- `multihubCheckPause` runs on each refresh after the present vote.
  - A hub counts as known if it is this hub, an id entry in the
    HubMembership, or a hub record on the destination.
  - Unknown ids raise a Warning Event, deduplicated per app by the sorted
    list.

## TDD record

| Red | Green | What | Red failures |
|---|---|---|---|
| (none) | `5c76f52b8` | pinning tests for existing behavior: removal while paused (`all`, this hub, the other hub), a paused hub's present vote still blocks removal, a paused root app, a paused hub refreshes and votes, the pause isn't in the definition, ignored with multihub off, a running operation finishes, takeover under `pause: all`, re-add while paused | n/a: all pass before and after, no implementation |
| `5db332146` | `07662d7a6` | a hub named in the pause, or outvoted, doesn't take over | 2 (control passes) |
| `eb4da38de` | `66618bdfb` | dry-runs while paused or outvoted | 2 subtests (control passes) |
| `d6df58a15` | `437ecf691` | `all` in any case; unknown-hub Warning | 2 (control passes) |

Before it was pushed, red `eb4da38de` was amended: its first version
asserted `Succeeded`. The dry-run did run, but it fails in the fake
cluster, which can't serve API discovery. The assertion is now that it ran
(it has a sync result).

`go test ./controller/...` passes. The multihub tests in `./controller/`
and `./controller/multihub/` pass under `-race`.

## How it was run

Lab scripts are in `hack/multi-hub-lab/` and were run from that directory:
- [`pause-removal.sh` @ dc19aaa97](https://github.com/ImIOImI/argo-cd/blob/dc19aaa97/hack/multi-hub-lab/pause-removal.sh);
- [`dry-run.sh` @ f236e4a85](https://github.com/ImIOImI/argo-cd/blob/f236e4a85/hack/multi-hub-lab/dry-run.sh);
- [`definition.sh` @ 4f6335c98](https://github.com/ImIOImI/argo-cd/blob/4f6335c98/hack/multi-hub-lab/definition.sh);
- `manual-sync.sh`, `wait-hook.sh`, `controller.sh`, `opstate.sh` and
  `hook-sleep.sh` from earlier notes.

The removal runs use a new parent app,
[`bootstrap/lab-parent.yaml` @ 07c756183](https://github.com/ImIOImI/argo-cd/blob/07c756183/hack/multi-hub-lab/bootstrap/lab-parent.yaml).
It prunes the Applications in `children/` and is synced by `lab-root`.
Each step was a commit, followed by a hard refresh of `lab-root` or
`lab-parent` on every hub, standing in for a webhook.

1. **Paused child removed from Git:**
   - `ddef3e39b` adds `lab-parent` and `lab-child`. All three hubs voted
     present (15:45:55–15:46:27), and it deployed;
   - `dc19aaa97` sets `pause: all` on `lab-child`, then its ConfigMap was
     drifted on the spoke. 39s later it was still drifted, and every hub
     showed "paused on every hub";
   - `700c085eb` removes `lab-child.yaml`, then `./pause-removal.sh watch`.
     Stock auto-sync refused the prune ("auto-sync will wipe out all
     resources", since it was the parent's only child);
   - `07c756183` sets `allowEmpty: true` on the parent. After the refresh,
     all three hubs voted absent at 15:51:36–37, hub-b recorded the
     removal, and the app and its resources were gone at 15:51:38. Two
     watchers were running, so some lines in the data file appear twice.
2. **Paused parent:**
   - `859bc3dda` re-adds `lab-child`, unpaused. All hubs voted present at
     15:52:39, and the removal record was cleared;
   - `9e109cc14` sets `pause: all` on `lab-parent`;
   - `da35b41b0` removes `lab-child.yaml`. `watch 200` showed it still
     there after 200s. `lab-parent` was OutOfSync on every hub with
     "paused on every hub by the multihub.argoproj.io/pause annotation";
   - `3fe1f5b0f` unpauses the parent. `lab-child` was gone from hub-b at
     15:58:11, hub-c at 15:58:12 and hub-a at 15:58:13, 6s after the
     refresh at 15:58:07.
3. **Takeover with hub-b named in the pause:**
   - setup: `./hook-sleep.sh 120 && ./bump.sh`, then waited for that sync,
     then `HUBS="hub-a hub-b hub-c" ./definition.sh pause hub-b`;
   - `./manual-sync.sh hub-a`, `./wait-hook.sh`, then
     `./controller.sh hub-a stop`;
   - **Attempt a** killed hub-a 1s after the hook started, before it had
     mirrored the operation. The Lease still mirrored hub-a's previous,
     finished operation, so no hub had anything to claim, and none did
     (see gap 1);
   - **Attempt b** waited 15s before the kill (the mirror read
     `running=True`). At 16:07:48 hub-b logged "not taking over another
     hub's orphaned operation | paused on this hub by the
     multihub.argoproj.io/pause annotation". In the same second hub-c
     took it over and adopted the running hook Job. hub-c finished at
     16:09:00 with one hook Job for the operation; the restarted hub-a
     showed hub-c's result.
4. **Dry-run:** `pause all` on every hub, then `./dry-run.sh hub-b`
   (Succeeded, `dryRun=true`) and `DRY=false ./dry-run.sh hub-b`
   ("Operation not started: paused on every hub …").
5. **Typo and `ALL`:**
   - `pause "hub-x, hub-c"`, then a refresh: a Warning on every hub at
     16:09:20, "the multihub.argoproj.io/pause annotation names hub-x,
     which isn't a declared or known hub, so it pauses nothing there (a
     typo?)";
   - `pause ALL`: a real sync on hub-a was refused, "paused on every hub".

Afterwards: `./definition.sh reset`, `./hook-sleep.sh 5 && ./bump.sh`.
`lab-parent` stays in the lab with an empty `children/`, for later Git
pruning runs.

Raw data: [data/2026-11-29-c9-pause-behaviours](data/2026-11-29-c9-pause-behaviours).

## Gaps

1. **A hub that dies before its first mirror leaves nothing to take over**
   (C3, found in run 3a). Between creating the hook and writing the mirror
   at the end of that pass, the Lease still shows the previous operation.
   No hub claims it, and the operation waits for the dead hub to return.
   When hub-a came back it resumed, and the hook Job of that attempt was
   created a second time (16:01:06, then 16:04:14). The cause of the
   re-creation wasn't verified. A fix could mirror before the first pass
   runs anything. This is separate from the pause. *Fixed 2026-12-24, and
   the re-creation explained (the sync engine re-runs an unrecorded
   `BeforeHookCreation` hook): see
   [2026-12-24-c3-first-pass-mirror.md](2026-12-24-c3-first-pass-mirror.md).*
2. **A parent needs `allowEmpty`** (or another child) to prune its last
   child. That's stock Argo CD behavior, but it matters for "remove the app
   from Git" workflows.
3. **Pausing a removal works only at the parent.** A paused child is
   removed; to hold a removal, pause the parent or the ApplicationSet's
   template. An ApplicationSet has no pause of its own, so its generated
   apps can only be paused through the template.
4. **The unknown-hub check knows ids, not selectors.** A hub that matches a
   membership selector but has never published a hub record on that
   destination counts as unknown.
