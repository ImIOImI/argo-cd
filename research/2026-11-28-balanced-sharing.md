# C7b: balanced refresh sharing across three hubs

**Date:** 2026-11-28 · **Fork commits:** `5f8c53996` → `b4bedc414`, `57e7c1e42` → `b7c709f94`
· **Lab image:** `argocd-multihub:b7c709f94`

## Summary

[2026-11-22-three-hubs.md](2026-11-22-three-hubs.md) found that C7's "skip if
another hub just refreshed" did one hub's worth of work in total, but left
most of it on whichever hub led (76% on one hub). C7b adds a rotating
**preferred hub** per app and refresh period.

The counts below exclude each hub's own root app (about 5 full refreshes per
hub per window, never shared).

| 10 min | hub-a | hub-b | hub-c | Total full |
|---|---|---|---|---|
| Before (three hubs, 120s, 11 apps) | **76%** (39) | 16% (8) | 8% (4) | 51 |
| **C7b, three hubs** (90s, 12 shared apps incl. lab-ms) | **41%** (29) | **34%** (24) | **25%** (18) | 71 |
| **C7b, hub-c stopped** | 42% (33) | 58% (46) | n/a | 79 |

- **The work is spread across all three hubs.** Over a 10-minute window
  there are about 80 preferred-hub draws (12 apps, about 7 periods each).
  For three hubs, the expected spread on that sample is roughly ±5 refreshes
  per hub, which 29/24/18 is within. A larger fleet or a longer window would
  even out further.
- **Total work is about 18% above one hub's worth:** the preferred hub
  refreshes even when another hub's result is fresh, which duplicates
  refreshes at period boundaries. Plain C7 had a similar overhead.
- **Failover needs no step:** with hub-c stopped, its records went stale
  and the other two took its share.

## Design (as built)

**The hash** (`controller/multihub/preferred.go`):
- `PreferredHub(app, slot, hubs)` is rendezvous hashing: FNV-1a over (app,
  slot, hub), mixed with splitmix64's finalizer, highest score wins, ties by
  name.
- Every hub computes the same answer.
- The choice rotates per slot, and removing a hub only moves the apps that
  preferred it.

**The live hubs** (`multihubLiveHubs`):
- Hub records seen within 90s (three heartbeats).
- Active members only, when a `HubMembership` is declared (a declared id
  counts only once seen live).
- Plus this hub, when it may act.

**In the periodic skip check**, the slot is `now / refreshPeriod`:
- When the live list names other hubs, the preferred hub refreshes, even
  with a fresh result elsewhere.
- The others accept a result up to 1.5 periods old, and refresh if it's
  older (the preferred hub is late or gone).
- A list of only this hub falls back to plain C7.

## TDD record

| Red | Green | What | Red failures |
|---|---|---|---|
| `5f8c53996` | `b4bedc414` | `PreferredHub` | 4 (deterministic/order-independent, even over apps, rotates over slots, minimal movement when a hub is removed) |
| `57e7c1e42` | `b7c709f94` | preferred hub in the skip check, `multihubLiveHubs` | 3. "Refresh when the preferred hub is late" is a guard that passes at red |

The second green first broke three existing C7 tests:
- With no hub records (no heartbeat in unit tests), the live list was just
  this hub, so it was always "preferred" and never skipped.
- Fix: a live list of only this hub falls back to plain C7, since it says
  nothing about the others.

`go test ./controller/...` passes at `b7c709f94`.

## How it was run

Lab scripts are in `hack/multi-hub-lab/` and were run from that directory.
Three hubs, `HubMembership` with every `role=hub` hub active and a 90s
refresh period, 12 shared apps (11 single-source plus lab-ms).

| Step | Command | Script (pinned) |
|---|---|---|
| Deploy, check that all three hub records are fresh | `./deploy-fork.sh`, `./membership.sh` | [`membership.sh` @ e12b24539](https://github.com/ImIOImI/argo-cd/blob/e12b24539/hack/multi-hub-lab/membership.sh) |
| Three hubs: 10 min starting 2 min after the deploy | `SINCE=15m ./refresh-counts.sh <from> <to>` | [`refresh-counts.sh` @ be596a122](https://github.com/ImIOImI/argo-cd/blob/be596a122/hack/multi-hub-lab/refresh-counts.sh) |
| hub-c stopped: 2 min settle, then 10 min | `./controller.sh hub-c stop`, as above, then `./controller.sh hub-c start` | [`controller.sh` @ fcc7bafb4](https://github.com/ImIOImI/argo-cd/blob/fcc7bafb4/hack/multi-hub-lab/controller.sh) |

Raw data: [data/2026-11-28-balanced-sharing](data/2026-11-28-balanced-sharing).

## Gaps

- **The spread is measured on a small sample.** A longer run or more apps
  would tighten the numbers.
- **About 18% duplicate work at period boundaries.** A preferred hub could
  skip when another hub's result is from this same slot; that's not built.
- **Event-driven refreshes are still not shared** (as in C7).
