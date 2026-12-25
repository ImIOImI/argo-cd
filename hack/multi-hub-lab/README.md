# Multi-hub lab

Three kind clusters: `hub-a` and `hub-b` both run **stock** Argo CD and both
manage the same `lab-app` on `spoke`. It measures how two controllers fight
today, which sets the baseline the multi-hub fork has to beat. Design notes:
[docs/proposals/multi-hub-active-active.md](../../docs/proposals/multi-hub-active-active.md).

```bash
./up.sh          # ~5 min: 3 clusters, Argo CD on both hubs, app registered on both
./observe.sh     # second terminal: one line every 2s
./bump.sh        # push one commit that changes the app
./down.sh
```

The hubs poll Git at different intervals (hub-a 30s, hub-b 180s, override with
`HUB_A_RECONCILE` / `HUB_B_RECONCILE`), so after `bump.sh` there is a window
where hub-a knows the new commit and hub-b does not.

## Experiments

| # | Run | Watch for |
|---|-----|-----------|
| E1 | Steady state, no pushes, 10 min | `cm_rv` should not move. If it does, the hubs fight even when they agree. |
| E2 | One `bump.sh` | `cm_gen` flipping between N and N+1, `cm_rv` climbing, until hub-b catches up. Time the window. |
| E3 | Count `hooks` after E2 | More than one new PreSync Job per commit = duplicated hook runs. |
| E4 | Repeat E2 with `selfHeal: false` on both hubs | The hypothesis is that skew churn needs self-heal. |
| E5 | Manual rollback on hub-b to an older revision | Hub-a's self-heal should undo it: the imperative-ops gap. |

`observe.log` keeps every sample (gitignored).

## Running the fork

`up.sh` starts the stock baseline above. The research notes since then run
the fork's controller on the same lab:

```bash
./deploy-fork.sh       # build this checkout and put it on every hub
./add-hub.sh hub-c     # a third hub (see the script for the steps after it)
./root.sh              # the root app: shared argocd-cm keys and HubMembership from Git
./apps.sh 10           # extra apps lab-1..lab-10 on every hub
```

Every script says what it does in its first lines. The main groups:

| Group | Scripts |
|---|---|
| Change things | `bump.sh`, `bump-ms.sh`, `hook-sleep.sh`, `rollout.sh`, `selfheal.sh`, `set-period.sh`, `multihub-env.sh` |
| Act like a user | `manual-sync.sh`, `dry-run.sh`, `rollback.sh`, `refresh.sh`, `refresh-both.sh` |
| Make a hub die | `controller.sh HUB stop\|start`, `kill-first-pass.sh` |
| Demos | `lifecycle.sh` (C8), `definition.sh` (C9), `pause-removal.sh`, `ms-app.sh`, `repro-r4.sh` |
| Look | `opstate.sh`, `state.sh`, `membership.sh`, `membership-status.sh`, `events.sh`, `decisions.sh`, `lease-log.sh`, `metrics.sh`, `config.sh`, `period.sh` |
| Count | `syncs.sh`, `ops-count.sh`, `refresh-counts.sh`, `first-pass.sh` |
| Wait | `wait-hook.sh`, `wait-lease.sh`, `wait-opmsg.sh`, `wait-refreshed.sh`, `wait-synced.sh` |
| Evidence | `collect.sh DIR` saves raw data for a research note |

`lab-hubs.sh` lists the hubs the other scripts act on (`LAB_HUBS` to choose).
