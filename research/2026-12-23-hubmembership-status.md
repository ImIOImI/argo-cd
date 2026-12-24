# HubMembership status: each hub's view of the hub group

**Date:** 2026-12-23 · **Fork commits:** `a18bdd41a` … `7afa0eb14` (4 red → green pairs, two of them for bugs found live) · **Lab images:** `argocd-multihub:a83989f2f`, `dea81dc79`, `7afa0eb14`

## Summary

`kubectl get hubmembership` had empty columns since the CRD was added
(2026-11-22). Now each hub writes its own view onto **its own copy** of the
HubMembership. Every hub has its own copy, synced from Git by its root app,
and the status is that hub's view. The detail was Troy's choice: **group
the spokes by what they see**.

```
$ kubectl get hubmembership
NAME      THIS-HUB   STATE    MEMBERS   QUORUM   AGE
default   hub-a      active   3         2        31d
```

```yaml
status:
  hub: {id: hub-a, state: active}        # active | watching | not-a-member
  activeMembers: 3                       # the strictest view: most active members on any spoke
  quorum: 2
  observedGeneration: 4
  conditions:
  - {type: Valid, status: "True", reason: InForce, lastTransitionTime: ...}
  views:                                 # spokes grouped by what this hub sees there
  - spokes: [https://spoke-control-plane:6443]
    active: [hub-a, hub-b, hub-c]
    watching: []
    silent: []                           # active, but no fresh hub record there
    quorum: 2
```

Live on three hubs:

| Run | What | Result |
|---|---|---|
| 1 | deploy | All three hubs filled the columns: 3 members, quorum 2, Valid. |
| 2 | hub-c's controller stopped, then started | hub-a and hub-b listed hub-c as **silent** 95s after the stop (the 90s live window plus a heartbeat). It still counted: 3 members, quorum 2. It was live again 17s after restarting. **Two bugs found** (below). |
| 3 | `refreshPeriod: 0s` committed | Every hub: **Valid=False, Rejected**, "the latest HubMembership was rejected; the last valid one stays in force: hubmembership: refreshPeriod must be more than 0", within 12–28s of the push. Still 3 members, quorum 2. |
| 4 | fixed, and hub-c declared `watching` | hub-c: `STATE watching`. Every hub: 2 members, quorum 2, `watching: [hub-c]`, Valid=True again, within 16–31s of the push. |
| 5 | hub-c active again | 3 members, quorum 2, everywhere. All 14 apps Synced on every hub. |

## What was built

- `multihub.BuildMembershipStatus(StatusInput, prev)` is a pure function:
  - It resolves the membership on each destination from the hub records
    there.
  - Destinations with the same active, watching and silent hubs, quorum
    and resolve error form one view. Views are ordered by most spokes
    first, then by spoke.
  - "Silent" means an active member without a record younger than the live
    window, the same window that sharing uses (three heartbeats, 90s).
  - `activeMembers` and `quorum` come from the strictest view. With no
    destination, they come from the hubs declared by id.
  - The `Valid` condition keeps its `lastTransitionTime` while its status
    doesn't change.
- `multihubWriteMembershipStatus` runs from the heartbeat (every 30s), after
  the hub records are published:
  - It covers the destinations that heartbeat published on, except the
    hub's own cluster.
  - This hub counts as live on them even before its own record reaches the
    Lease cache.
  - It writes only through the **status subresource**, so the spec isn't
    touched, and only when the status changed.
  - Each write logs one info line: "multihub: HubMembership status updated"
    with state, active, quorum and views.
- The controller keeps the dynamic client it watches the HubMembership
  with (`multihubDynamic`).

## Bugs found live

1. **A restarted hub wrote "0 members, quorum 0" for 30s**
   (`a83989f2f`). Its first heartbeat ran before its Lease cache had
   synced, so it saw no spoke. Fixed: while none of the destinations it
   published on has a ready cache, it writes nothing. A hub with only its
   own cluster still writes.
2. **Every hub rewrote its status on every heartbeat** (`dea81dc79`: 5
   writes in 130s each). The API server returns stored whole numbers as
   `int64`, but the new status decoded from JSON has `float64`, so
   `reflect.DeepEqual` never matched. The fake dynamic client keeps what
   was written, so the "written only on change" unit test had passed.
   Fixed: both sides are compared as `MembershipStatus` decoded from JSON.
   After the fix (`7afa0eb14`): **0 writes in 150s** of a stable lab.

## TDD record

| Red | Green | What | Red failures |
|---|---|---|---|
| `a18bdd41a` | `8b8debf09` | `BuildMembershipStatus`: grouping, the odd spoke, watching, this hub's state, no spokes, a resolve error, the Valid condition | 7 (determinism passes on the stub) |
| `c05f133fb` | `32af782b3` | the heartbeat writes it, only on change; a rejected version; nothing without a HubMembership | 3 (control passes) |
| `4aad70324` | `dea81dc79` | bug 1: nothing before the Lease cache is ready | 1 |
| `f544a270e` | `7afa0eb14` | bug 2: an unchanged status, stored as the API server returns it, isn't rewritten | 1 |

`go test ./controller/...` passes. The multihub tests in `./controller/`
and `./controller/multihub/` pass under `-race`.

## How it was run

From `hack/multi-hub-lab/`, with
[`membership-status.sh` @ a83989f2f](https://github.com/ImIOImI/argo-cd/blob/a83989f2f/hack/multi-hub-lab/membership-status.sh),
`deploy-fork.sh` and `controller.sh`:

1. `./deploy-fork.sh`, then `kubectl get hubmembership` and
   `./membership-status.sh` once hub-c had written.
2. `./controller.sh hub-c stop`, polled until hub-a listed hub-c as silent,
   `./membership-status.sh`, `./controller.sh hub-c start`, polled until
   it was live again, `./membership-status.sh`. After each fix:
   `./deploy-fork.sh`, then each hub's "HubMembership status updated" log
   lines, then the count of those lines over a 150s window starting 2
   minutes after the deploy.
3. Commit `dfc1f4fff` (`refreshPeriod: 0s` in
   `bootstrap/hubmembership.yaml`), a hard refresh of `lab-root` on every
   hub, polled until every hub showed Valid=False, `./membership-status.sh`.
4. Commit `5e5a59702` (`90s` again, plus `- {id: hub-c, state: watching}`),
   the same refresh, polled, `./membership-status.sh`.
5. Commit `d6ed1ac91` (hub-c's entry removed), the same.

Raw data: [data/2026-12-23-hubmembership-status](data/2026-12-23-hubmembership-status).
`run2-hubc-back-zero-bug.txt` shows bug 1. `run2b-restart-writes-rewrite-bug.txt`
shows bug 2. `run2c-stable-no-writes.txt` is the check after the fix.

## Gaps

1. **Unreachable spokes don't appear.** A view covers only the destinations
   this heartbeat could publish on. A spoke the hub can't reach drops out
   of the status instead of being listed as unreachable.
2. **The CRD's status schema is still open** (`x-kubernetes-preserve-unknown-fields`).
   The fields could be declared in the CRD once their shape settles.
3. **Watching and non-member hubs' refusals** are still logged at debug
   only (gap 3 of the 2026-11-22 note). The status now shows a hub's state,
   but not each refused sync.
